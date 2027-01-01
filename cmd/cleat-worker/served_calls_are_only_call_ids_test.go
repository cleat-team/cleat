package main

import (
	"sort"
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
//
// cleat#4979: assertions (a)-(d) hold equally for a filter that is NARROWER than "call.": one
// that also dropped a served id would leave every row a call.* id and keep them green. So (e) and
// (f) are positive controls, each reading the expected ids a different way:
//
//   - (e) rebuilds the expected set from contract.BuildServed with no row filter of its own, then
//     keeps the ids starting with "call." and compares the two sets for EQUALITY. It catches any
//     dropped or extra id, and shares the builder with the code under test.
//   - (f) lists five ids by hand from deploy/capabilities/database.yaml and requires each to be a
//     served row. It does not depend on the builder, and covers only those five. Two of them
//     (call.set_query_state, call.plugin_call) carry no "cleat_" in the host name, which is what
//     a filter narrowed to "call.cleat_" would drop.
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

		// (e) the rows are EXACTLY the call.* part of what the builder serves and disables.
		wantServed, wantDisabled := expectedCallIDs(t, store, factory, fetchEnabled)
		if len(wantServed) == 0 {
			t.Fatalf("the unfiltered builder served no call.* id (fetch=%v), so (e) is vacuous", fetchEnabled)
		}
		gotServed, gotDisabled := map[string]bool{}, map[string]bool{}
		for _, r := range rows {
			if r.State == engine.CapabilityServed {
				gotServed[r.ID] = true
			} else {
				gotDisabled[r.ID] = true
			}
		}
		compareIDSets(t, fetchEnabled, "served rows", gotServed, wantServed)
		compareIDSets(t, fetchEnabled, "disabled rows", gotDisabled, wantDisabled)
		compareIDSets(t, fetchEnabled, "servedCallIDsFrom", servedCallIDsFrom(rows), wantServed)

		// (f) five ids listed by hand, none of them read back from the builder.
		for _, id := range mustServeCallIDs {
			if r, ok := state[id]; !ok || r.State != engine.CapabilityServed || r.DisabledBy != "" {
				t.Errorf("servedCalls(fetch=%v): %q = %+v (present=%v), want a served row with no source", fetchEnabled, id, r, ok)
			}
			if !servedCallIDsFrom(rows)[id] {
				t.Errorf("servedCallIDsFrom(fetch=%v) does not include %q", fetchEnabled, id)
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

// mustServeCallIDs are served by the database tier in deploy/capabilities/database.yaml under both
// fetch settings. Keep the list short and hand-written: its value is that it does not come from the
// builder.
var mustServeCallIDs = []string{
	"call.cleat_sleep",
	"call.cleat_poll_work",
	"call.cleat_complete",
	"call.set_query_state",
	"call.plugin_call",
}

// expectedCallIDs asks contract.BuildServed directly, so the expectation does not pass through
// servedCalls' own filter, and returns the call.* served ids and the call.* disabled ids.
func expectedCallIDs(t *testing.T, store engine.WorkflowStore, factory engine.StoreFactory, fetchEnabled bool) (served, disabled map[string]bool) {
	t.Helper()
	shape, err := processShape(store, factory)
	if err != nil {
		t.Fatalf("processShape: %v", err)
	}
	reg, err := loadedRegistry()
	if err != nil {
		t.Fatalf("loadedRegistry: %v", err)
	}
	ad, err := embeddedFileAd()
	if err != nil {
		t.Fatalf("embeddedFileAd: %v", err)
	}
	shape.WorkflowFetchEnabled = fetchEnabled
	built, err := contract.BuildServed(reg, ad, shape,
		effectiveLimits(nil, *maxBodySize, *maxPriorityMagnitude),
		func() (bool, error) { return false, nil })
	if err != nil {
		t.Fatalf("BuildServed: %v", err)
	}
	served, disabled = map[string]bool{}, map[string]bool{}
	for _, id := range built.Capabilities {
		if strings.HasPrefix(id, "call.") {
			served[id] = true
		}
	}
	for _, e := range built.Disabled {
		if strings.HasPrefix(e.ID, "call.") {
			disabled[e.ID] = true
		}
	}
	return served, disabled
}

// compareIDSets reports the ids missing from got and the ids extra in it, by name and sorted.
func compareIDSets(t *testing.T, fetchEnabled bool, what string, got, want map[string]bool) {
	t.Helper()
	var missing, extra []string
	for id := range want {
		if !got[id] {
			missing = append(missing, id)
		}
	}
	for id := range got {
		if !want[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Errorf("servedCalls(fetch=%v) %s differ from the builder's call.* ids: missing %v, extra %v", fetchEnabled, what, missing, extra)
	}
}
