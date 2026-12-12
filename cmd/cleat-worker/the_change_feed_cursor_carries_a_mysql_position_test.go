package main

import (
	"errors"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4553 (MySQL, read). A MySQL feed's position is change_feed_counter.pos carried in XID with Seq 0; the cursor's wire form is the same on both
// dialects. No database. The test pins the wire form the position decision relies on.
func TestAMySQLShapedCursorRoundTripsAndAPostgreSQLCursorStillDecodes(t *testing.T) {
	for name, pos := range map[string]engine.ChangeFeedPosition{
		"MySQL shape (counter, Seq 0)":       {XID: 42, Seq: 0},
		"PostgreSQL shape (xid8 above 2^32)": {XID: 9_000_000_000, Seq: 3},
	} {
		in := engine.ChangeFeedCursor{Epoch: "e1", Pos: pos}
		got, err := decodeChangeFeedCursor(encodeChangeFeedCursor(in, "t1", "wfd"), "t1", "wfd")
		if err != nil || got != in {
			t.Fatalf("%s: decoded %+v err=%v, want %+v", name, got, err, in)
		}
	}
	raw := encodeChangeFeedCursor(engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 42}}, "t1", "wfd")
	if _, err := decodeChangeFeedCursor(raw, "t1", "other"); !errors.Is(err, errChangeFeedCursorOther) {
		t.Fatalf("a cursor for another definition: err=%v, want errChangeFeedCursorOther", err)
	}
}
