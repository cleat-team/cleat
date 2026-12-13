package engine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4946 slice 3a, the plugin precedent's mirror (TestAFailedPluginWriteLeavesNoPublishedWorker):
// a registration whose capability write fails must leave NO published worker on every dialect.
// RegisterUnderKeyGate is a transaction on PostgreSQL and SQL Server, so the worker's row rolls
// back whatever the order of its statements; on MySQL it is a named lock, not a transaction, so
// the order is the only thing standing between a failed capability write and a worker that stays
// published with no record of what it serves.
//
// The record's table is renamed away to make the write fail (the control: the record cannot be
// read while it is gone), and put back, by content of the name, however the test ends.
func TestAFailedCapabilityWriteLeavesNoPublishedWorker(t *testing.T) {
	for _, tc := range []struct {
		name         string
		tdialect     testutil.Dialect
		edialect     Dialect
		gone, back   string
		tableForRead string
	}{
		{"postgres", testutil.DialectPostgres, DialectPostgres,
			`ALTER TABLE admin.registered_capabilities RENAME TO registered_capabilities_gone`,
			`ALTER TABLE admin.registered_capabilities_gone RENAME TO registered_capabilities`,
			"admin.registered_capabilities_gone"},
		{"mysql", testutil.DialectMySQL, DialectMySQL,
			`RENAME TABLE registered_capabilities TO registered_capabilities_gone`,
			`RENAME TABLE registered_capabilities_gone TO registered_capabilities`,
			"registered_capabilities_gone"},
		{"mssql", testutil.DialectMSSQL, DialectMSSQL,
			`EXEC sp_rename N'admin.registered_capabilities', N'registered_capabilities_gone'`,
			`EXEC sp_rename N'admin.registered_capabilities_gone', N'registered_capabilities'`,
			"admin.registered_capabilities_gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.TestDB(t, tc.tdialect)
			t.Cleanup(func() { db.Close() })
			testutil.SetupFullSchema(t, db, tc.tdialect)
			ctx := context.Background()
			workers := &WorkerRegistry{DB: db, Dialect: tc.edialect}
			rec := &CapabilityRecord{DB: db, Dialect: tc.edialect}

			// A crashed earlier run may have left the table renamed; put it back first.
			var leftover int
			if err := db.QueryRow(`SELECT count(*) FROM ` + tc.tableForRead).Scan(&leftover); err == nil {
				if _, err := db.Exec(tc.back); err != nil {
					t.Fatalf("restore a capability table a previous run left renamed: %v", err)
				}
			}
			if _, err := db.Exec(tc.gone); err != nil {
				t.Fatalf("rename the capability record away: %v", err)
			}
			restored := false
			restore := func() {
				if !restored {
					restored = true
					if _, err := db.Exec(tc.back); err != nil {
						t.Errorf("RESTORE FAILED, the capability record is still renamed: %v", err)
					}
				}
			}
			t.Cleanup(restore)

			// The control: the failure the test depends on is real.
			if _, err := rec.ServedCapabilities(ctx, []string{"call.anything"}); err == nil {
				t.Fatal("the capability record was readable with its table renamed away, so this would not test a failed capability write")
			}

			id := fmt.Sprintf("failed-capability-write-%d-%s", time.Now().UnixNano(), tc.name)
			t.Cleanup(func() { _ = workers.Deregister(context.Background(), id) })
			checkRan := false
			err := workers.RegisterUnderKeyGate(ctx, WorkerRegistration{
				WorkerID: id, Hostname: "h", PID: 1,
				Capabilities: []CapabilityRow{{ID: "call.test_failed_write", State: CapabilityServed}},
			}, func(context.Context) error { checkRan = true; return nil })
			if err == nil {
				t.Fatal("a registration whose capability write failed reported success")
			}
			if checkRan {
				t.Error("the secrets check ran for a registration that never completed")
			}
			var n int
			if qerr := db.QueryRow(`SELECT count(*) FROM `+workers.table()+` WHERE worker_id = `+tc.edialect.placeholder(1), id).Scan(&n); qerr != nil {
				t.Fatalf("count the worker row: %v", qerr)
			}
			if n != 0 {
				t.Errorf("%d worker row(s) left published after a failed capability write, want 0 (on MySQL the span is not a transaction)", n)
			}
			restore()

			// The positive case: with the table back, the same writer lands two rows. This
			// proves the failure above was the table being gone, not the writer being broken.
			back := "call.test_after_restore_" + tc.name
			if err := recordCapabilitiesOn(ctx, db, tc.edialect, []CapabilityRow{
				{ID: back, State: CapabilityServed},
				{ID: back, State: CapabilityDisabled, DisabledBy: "--enable-workflow-fetch"},
			}); err != nil {
				t.Fatalf("record rows after restoring the table: %v", err)
			}
			got, err := rec.ServedCapabilities(ctx, []string{back})
			if err != nil {
				t.Fatalf("read back the restored record: %v", err)
			}
			if !got[back].Served || !got[back].Disabled {
				t.Errorf("after restore the record holds %+v, want both a served and a disabled row", got[back])
			}
		})
	}
}
