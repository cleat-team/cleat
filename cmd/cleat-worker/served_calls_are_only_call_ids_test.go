package main

import (
	"strings"
	"testing"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/engine"
)

// cleat#4946 slice 3a: servedCalls writes only `call.*` rows, maps the three served states as
// the capability record expects, and servedCallIDsFrom keeps the SERVED ids only.
//
// The PostgreSQL/unsharded shape with the change-feed switch off is the KNOWN-POSITIVE for the
// filter: unfiltered, BuildServed puts guarantee.change-feed.cursor-expiry in served.Disabled
// under a constant-false reader, and the helper would record a guarantee -- an id no workflow
// can require -- as a disabled capability row.
func TestServedCallsAreOnlyCallIDs(t *testing.T) {
	store := &mockStore{}
	factory := &fixedDialectFactory{dialect: engine.DialectPostgres}

	for _, fetchEnabled := range []bool{false, true} {
		rows, err := servedCalls(store, factory, fetchEnabled)
		if err != nil {
			t.Fatalf("servedCalls(fetch=%v): %v", fetchEnabled, err)
		}
		if len(rows) == 0 {
			t.Fatalf("servedCalls(fetch=%v) returned no rows, so the assertions below are vacuous", fetchEnabled)
		}

		state := make(map[string]engine.CapabilityRow, len(rows))
		for _, r := range rows {
			// (a) every id is a call.* id -- no guarantee, no anything else.
			if !strings.HasPrefix(r.ID, "call.") {
				t.Errorf("servedCalls returned id %q, which is not a call.* id", r.ID)
			}
			state[r.ID] = r
		}
		// (c) the exact row the unfiltered helper would write is absent.
		if _, ok := state[contract.IDChangeFeed]; ok {
			t.Errorf("servedCalls recorded the change-feed guarantee %q as a capability row", contract.IDChangeFeed)
		}

		// (b) call.cleat_fetch follows --enable-workflow-fetch.
		fetch, ok := state[contract.IDWorkflowFetch]
		if !ok {
			t.Fatalf("servedCalls(fetch=%v) did not include %q at all", fetchEnabled, contract.IDWorkflowFetch)
		}
		if fetchEnabled {
			if fetch.State != engine.CapabilityServed || fetch.DisabledBy != "" {
				t.Errorf("with --enable-workflow-fetch on, %q = %+v, want served with no source", contract.IDWorkflowFetch, fetch)
			}
		} else {
			if fetch.State != engine.CapabilityDisabled || fetch.DisabledBy != contract.FlagWorkflowFetch {
				t.Errorf("with --enable-workflow-fetch off, %q = %+v, want disabled by %q",
					contract.IDWorkflowFetch, fetch, contract.FlagWorkflowFetch)
			}
		}

		// (d) servedCallIDsFrom keeps the served rows only.
		ids := servedCallIDsFrom(rows)
		if len(ids) == 0 {
			t.Fatalf("servedCallIDsFrom(fetch=%v) returned no ids, so its assertions are vacuous", fetchEnabled)
		}
		if fetchEnabled != ids[contract.IDWorkflowFetch] {
			t.Errorf("servedCallIDsFrom(fetch=%v) has %q = %v, want %v",
				fetchEnabled, contract.IDWorkflowFetch, ids[contract.IDWorkflowFetch], fetchEnabled)
		}
		// A disabled row is present in rows but must never be in the served set.
		for _, r := range rows {
			if r.State == engine.CapabilityDisabled && ids[r.ID] {
				t.Errorf("servedCallIDsFrom includes %q, which is a DISABLED row", r.ID)
			}
		}
	}
}
