package main

import (
	"errors"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4553 (SQL Server, read). A SQL Server feed's position is CONVERT(bigint, workflow_changes.pos) carried in XID with Seq 0, so the cursor's wire form (x: base-10 text,
// s: a present 0) is the MySQL shape and no encoding changed. No database. The largest value a rowversion read as a bigint can take is MaxInt64.
func TestASQLServerShapedCursorRoundTripsAndAPostgreSQLCursorStillDecodes(t *testing.T) {
	for name, pos := range map[string]engine.ChangeFeedPosition{
		"SQL Server shape (rowversion as bigint, Seq 0)": {XID: 0x7FFF_FFFF_FFFF_FFFE, Seq: 0},
		"SQL Server shape (small)":                       {XID: 2024, Seq: 0},
		"PostgreSQL shape (xid8 above 2^32)":             {XID: 9_000_000_000, Seq: 3},
	} {
		in := engine.ChangeFeedCursor{Epoch: "e1", Pos: pos}
		got, err := decodeChangeFeedCursor(encodeChangeFeedCursor(in, "t1", "wfd"), "t1", "wfd")
		if err != nil || got != in {
			t.Fatalf("%s: decoded %+v err=%v, want %+v", name, got, err, in)
		}
	}
	raw := encodeChangeFeedCursor(engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 2024}}, "t1", "wfd")
	if _, err := decodeChangeFeedCursor(raw, "t1", "other"); !errors.Is(err, errChangeFeedCursorOther) {
		t.Fatalf("a cursor for another definition: err=%v, want errChangeFeedCursorOther", err)
	}
	if _, err := decodeChangeFeedCursor(raw, "t2", "wfd"); !errors.Is(err, errChangeFeedCursorOther) {
		t.Fatalf("a cursor for another tenant: err=%v, want errChangeFeedCursorOther", err)
	}
}
