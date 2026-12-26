package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4946 slice 3a: the pool capability record is written from EVERY WorkerRegistration
// construction site, and the lapse re-registration is one of them (registerInWorkerRegistry).
// It carries the plugin names already; it must carry the capability rows for the same reason.
//
// The test makes the record's contents attributable to the re-registration alone: the
// registration made directly against the registry below carries NO capability rows, so a
// `served` row for the id afterwards can only have come from registerInWorkerRegistry. With
// `Capabilities` dropped from that literal this goes red on the empty map, not on a compile
// error -- the field is simply left at its zero value there.
func TestALapseReregistrationRecordsWhatTheWorkerServes(t *testing.T) {
	db := testutil.SuiteTestDB(t, "cleat_worker")
	ctx := context.Background()
	reg := &engine.WorkerRegistry{DB: db, Dialect: engine.DialectPostgres}

	// Unique per run: the record is never deleted from, so a fixed id would be `served` from
	// an earlier run in the same suite database and the test could pass without this run
	// writing anything.
	stamp := time.Now().UnixNano()
	workerID := fmt.Sprintf("lapse-caps-%d", stamp)
	callID := fmt.Sprintf("call.lapse-reregistration-%d", stamp)
	t.Cleanup(func() { _ = reg.Deregister(context.Background(), workerID) })

	if err := reg.Register(ctx, engine.WorkerRegistration{
		WorkerID:         workerID,
		Hostname:         "lapse-caps",
		ConnectionBudget: 1,
	}); err != nil {
		t.Fatalf("first registration: %v", err)
	}

	w := &Worker{
		id:             workerID,
		ctx:            ctx,
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Metrics:        newTestPrometheus(),
		workerRegistry: reg,
		servedCapabilityRows: []engine.CapabilityRow{
			{ID: callID, State: engine.CapabilityServed},
		},
	}
	if err := w.registerInWorkerRegistry(ctx); err != nil {
		t.Fatalf("lapse re-registration: %v", err)
	}

	rec := &engine.CapabilityRecord{DB: db, Dialect: engine.DialectPostgres}
	got, err := rec.ServedCapabilities(ctx, []string{callID})
	if err != nil {
		t.Fatalf("read the capability record: %v", err)
	}
	st, ok := got[callID]
	if !ok {
		t.Fatalf("the lapse re-registration recorded no capability row for %q; the record holds %v. "+
			"A re-registration that writes the plugin names and not the served capability ids "+
			"leaves the two records disagreeing about a worker that is demonstrably registering", callID, got)
	}
	if !st.Served {
		t.Fatalf("the record holds %q but not as served: %+v", callID, st)
	}
}
