package engine

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4946 slice 3a: the pool capability record's key is the whole tuple
// (capability_id, state, disabled_by), the write is insert-if-absent, and the read aggregates
// a served and a disabled row for one id rather than letting one replace the other. This is
// the restart flip the design names (tier-capabilities.md §9.9 item 2): a worker restarts with
// --enable-workflow-fetch off and its call.cleat_fetch row turns disabled, while the served row
// an older worker wrote must survive.
func TestThePoolCapabilityRecordKeepsTheWholeTuple(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tdialect testutil.Dialect
		edialect Dialect
	}{
		{"postgres", testutil.DialectPostgres, DialectPostgres},
		{"mysql", testutil.DialectMySQL, DialectMySQL},
		{"mssql", testutil.DialectMSSQL, DialectMSSQL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.TestDB(t, tc.tdialect)
			t.Cleanup(func() { db.Close() })
			testutil.SetupFullSchema(t, db, tc.tdialect)
			ctx := context.Background()
			rec := &CapabilityRecord{DB: db, Dialect: tc.edialect}

			// Distinct ids per run and per dialect: the table's DELETE is revoked in
			// production, so a row is not necessarily removable, and a stale served row from
			// an earlier run would make another test's tier-lacks-capability case pass for
			// the wrong reason.
			stamp := time.Now().UnixNano()
			id := fmt.Sprintf("call.test_coexist_%d_%s", stamp, tc.name)
			never := fmt.Sprintf("call.test_never_%d_%s", stamp, tc.name)

			// Before anything is recorded, an id is ABSENT and that is not an error. Without
			// this control the assertions below would agree with a read that returned every
			// id as served.
			got, err := rec.ServedCapabilities(ctx, []string{never})
			if err != nil {
				t.Fatalf("ServedCapabilities on a never-recorded id: %v", err)
			}
			if _, ok := got[never]; ok {
				t.Fatalf("a never-recorded id read back as %+v, want absent", got[never])
			}

			// Empty input returns an empty map without a query. A nil querier proves the
			// "without a query" half: any statement would panic on it.
			if empty, err := servedCapabilitiesOn(ctx, nil, tc.edialect, nil); err != nil {
				t.Fatalf("servedCapabilitiesOn with no ids: %v", err)
			} else if len(empty) != 0 {
				t.Fatalf("servedCapabilitiesOn with no ids returned %d entries, want 0", len(empty))
			}

			// COEXIST: one served row and one disabled row for the same id.
			if err := recordCapabilitiesOn(ctx, db, tc.edialect, []CapabilityRow{
				{ID: id, State: CapabilityServed},
				{ID: id, State: CapabilityDisabled, DisabledBy: "--enable-workflow-fetch"},
			}); err != nil {
				t.Fatalf("record a served and a disabled row for one id: %v", err)
			}
			got, err = rec.ServedCapabilities(ctx, []string{id})
			if err != nil {
				t.Fatalf("ServedCapabilities: %v", err)
			}
			st := got[id]
			if !st.Served || !st.Disabled {
				t.Fatalf("state for one id recorded served+disabled = %+v, want both true", st)
			}
			if len(st.DisabledBy) != 1 || st.DisabledBy[0] != "--enable-workflow-fetch" {
				t.Fatalf("DisabledBy = %v, want [--enable-workflow-fetch]", st.DisabledBy)
			}

			// INSERT-IF-ABSENT: recording the same tuple twice leaves one row and touches no
			// timestamp. Read the timestamps aside first so the comparison is against the
			// row that exists, not against a freshly computed value.
			before := capabilityTimestamps(t, db, tc.edialect, id, CapabilityServed, "")
			if err := recordCapabilitiesOn(ctx, db, tc.edialect, []CapabilityRow{{ID: id, State: CapabilityServed}}); err != nil {
				t.Fatalf("record an existing tuple a second time: %v", err)
			}
			after := capabilityTimestamps(t, db, tc.edialect, id, CapabilityServed, "")
			if !sameSQLValue(before[0], after[0]) || !sameSQLValue(before[1], after[1]) {
				t.Errorf("an insert-if-absent re-record changed first_seen_at/last_seen_at: %v -> %v", before, after)
			}
			var rows int
			if err := db.QueryRow("SELECT count(*) FROM "+tc.edialect.registeredCapabilitiesTable()+
				" WHERE capability_id = "+tc.edialect.placeholder(1)+
				" AND state = "+tc.edialect.placeholder(2)+
				" AND disabled_by = "+tc.edialect.placeholder(3),
				id, CapabilityServed, "").Scan(&rows); err != nil {
				t.Fatalf("count the existing served row: %v", err)
			}
			if rows != 1 {
				t.Errorf("%d served rows for one id after re-recording the same tuple, want 1", rows)
			}

			// A RESTARTING WORKER CANNOT FLIP THE OUTCOME: record served, then disabled, and
			// the read still reports a served row. An upsert keyed on capability_id alone
			// would have replaced it.
			flip := fmt.Sprintf("call.test_flip_%d_%s", stamp, tc.name)
			if err := recordCapabilitiesOn(ctx, db, tc.edialect, []CapabilityRow{{ID: flip, State: CapabilityServed}}); err != nil {
				t.Fatalf("record the served row: %v", err)
			}
			if err := recordCapabilitiesOn(ctx, db, tc.edialect, []CapabilityRow{
				{ID: flip, State: CapabilityDisabled, DisabledBy: "--enable-workflow-fetch"},
			}); err != nil {
				t.Fatalf("record the disabled row for the same id: %v", err)
			}
			got, err = rec.ServedCapabilities(ctx, []string{flip})
			if err != nil {
				t.Fatalf("ServedCapabilities after the flip: %v", err)
			}
			if !got[flip].Served {
				t.Errorf("a disabled row erased the earlier served row: state = %+v, want Served=true", got[flip])
			}
		})
	}
}

// capabilityTimestamps reads a row's first_seen_at and last_seen_at as driver values, so two
// reads can be compared without assuming a dialect's time type.
func capabilityTimestamps(t *testing.T, db *sql.DB, d Dialect, id, state, disabledBy string) [2]any {
	t.Helper()
	var out [2]any
	if err := db.QueryRow("SELECT first_seen_at, last_seen_at FROM "+d.registeredCapabilitiesTable()+
		" WHERE capability_id = "+d.placeholder(1)+
		" AND state = "+d.placeholder(2)+
		" AND disabled_by = "+d.placeholder(3),
		id, state, disabledBy).Scan(&out[0], &out[1]); err != nil {
		t.Fatalf("read the timestamps: %v", err)
	}
	return out
}

// sameSQLValue compares two driver-returned values by their rendered form, which is stable
// across a repeated read of the same row on every dialect and does not assume time.Time.
func sameSQLValue(a, b any) bool {
	return fmt.Sprint(a) == fmt.Sprint(b)
}
