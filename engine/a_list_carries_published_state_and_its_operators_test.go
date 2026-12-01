package engine

// cleat#4541, part (a). The listing gained two things beside the equality filter of cleat#3775:
//
//   - operators over published state: `!=`, `in` and `not_in`, as WorkflowFilter.QueryStateNe, QueryStateIn and
//     QueryStateNotIn;
//   - IncludeState (and StateKeys), which returns each run's published state in the same statement.
//
// The statements are written three ways (PostgreSQL's `@>`, MySQL's JSON_CONTAINS, SQL Server's OPENJSON), so
// this runs on every registered backend. The fixture is built so that each way they could differ shows up:
//
//   - a run that NEVER PUBLISHED a key is selected by `!=` and `not_in` and not by `in`. This is the property
//     the SQL has to be written carefully to keep, because the obvious `NOT (query_state @> ...)` is NULL where
//     query_state is NULL and drops the run from both sides. One fixture run has a NULL column for that reason,
//     and "the count of = and the count of != add up to every run" is asserted, not assumed;
//   - case, an empty value, an empty key and a value full of metacharacters are exact, as for `=`;
//   - an operator and an equality compose, and the count agrees with the page.

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

const oddStateValue = "a\"b\\c é 100%_"

// stateFixtureRuns is the published state of each run in the fixture, by name. "never" publishes nothing, and
// "null" has its column set to NULL after publishing (see nullOutPublishedState).
var stateFixtureRuns = []struct {
	name  string
	state map[string]string
}{
	{"open123", map[string]string{"order_id": "123", "status": "open"}},
	{"closed123", map[string]string{"order_id": "123", "status": "closed"}},
	{"open456", map[string]string{"order_id": "456", "status": "open"}},
	{"never", nil},
	{"upperKey", map[string]string{"ORDER_ID": "123"}},
	{"upperVal", map[string]string{"order_id": "789", "status": "Open"}},
	{"emptyVal", map[string]string{"note": ""}},
	{"emptyKey", map[string]string{"": "v"}},
	{"odd", map[string]string{"note": oddStateValue}},
	{"null", map[string]string{"status": "open"}}, // NULLed below: it must read as "published nothing"
}

// stateOperatorCases is the table both the SQL and the window search are held to. Each expectation is written
// out by hand from the fixture above, not computed, so neither implementation is its own oracle.
var stateOperatorCases = []struct {
	name   string
	filter WorkflowFilter
	want   []string
}{
	{"ne selects everyone who did not publish key=value, including a run that never published the key",
		WorkflowFilter{QueryStateNe: map[string]string{"status": "open"}},
		[]string{"closed123", "never", "upperKey", "upperVal", "emptyVal", "emptyKey", "odd", "null"}},
	{"ne is case-sensitive in the value: Open is not open",
		WorkflowFilter{QueryStateNe: map[string]string{"status": "Open"}},
		[]string{"open123", "closed123", "open456", "never", "upperKey", "emptyVal", "emptyKey", "odd", "null"}},
	{"ne is case-sensitive in the key: ORDER_ID is a different key",
		WorkflowFilter{QueryStateNe: map[string]string{"ORDER_ID": "123"}},
		[]string{"open123", "closed123", "open456", "never", "upperVal", "emptyVal", "emptyKey", "odd", "null"}},
	{"ne on a key nobody published selects every run",
		WorkflowFilter{QueryStateNe: map[string]string{"nope": "x"}},
		[]string{"open123", "closed123", "open456", "never", "upperKey", "upperVal", "emptyVal", "emptyKey", "odd", "null"}},
	{"ne against an empty value excludes the run that published an empty value, and only it",
		WorkflowFilter{QueryStateNe: map[string]string{"note": ""}},
		[]string{"open123", "closed123", "open456", "never", "upperKey", "upperVal", "emptyKey", "odd", "null"}},
	{"in selects a run that published the key with any of the values",
		WorkflowFilter{QueryStateIn: map[string][]string{"status": {"open", "closed"}}},
		[]string{"open123", "closed123", "open456"}},
	{"in with one value is the equality",
		WorkflowFilter{QueryStateIn: map[string][]string{"status": {"open"}}},
		[]string{"open123", "open456"}},
	{"in does not select a run that never published the key",
		WorkflowFilter{QueryStateIn: map[string][]string{"status": {"nope"}}},
		nil},
	{"in over a key nobody published selects nothing",
		WorkflowFilter{QueryStateIn: map[string][]string{"nope": {""}}},
		nil},
	{"in is case-sensitive: Open and open are different members",
		WorkflowFilter{QueryStateIn: map[string][]string{"status": {"Open"}}},
		[]string{"upperVal"}},
	{"in with an empty value finds the run that published an empty value",
		WorkflowFilter{QueryStateIn: map[string][]string{"note": {""}}},
		[]string{"emptyVal"}},
	{"in finds a value with a quote, a backslash, a percent sign and an accent by equality",
		WorkflowFilter{QueryStateIn: map[string][]string{"note": {"x", oddStateValue}}},
		[]string{"odd"}},
	{"a LIKE wildcard in an in-value is not a wildcard",
		WorkflowFilter{QueryStateIn: map[string][]string{"note": {"a\"b\\c é 100%"}}},
		nil},
	{"in finds the empty key",
		WorkflowFilter{QueryStateIn: map[string][]string{"": {"v", "w"}}},
		[]string{"emptyKey"}},
	{"not_in selects a run that never published the key as well as one that published another value",
		WorkflowFilter{QueryStateNotIn: map[string][]string{"status": {"open", "closed"}}},
		[]string{"never", "upperKey", "upperVal", "emptyVal", "emptyKey", "odd", "null"}},
	{"not_in over a key nobody published selects every run",
		WorkflowFilter{QueryStateNotIn: map[string][]string{"nope": {"a", "b"}}},
		[]string{"open123", "closed123", "open456", "never", "upperKey", "upperVal", "emptyVal", "emptyKey", "odd", "null"}},
	{"an equality and a ne compose",
		WorkflowFilter{QueryState: map[string]string{"order_id": "123"}, QueryStateNe: map[string]string{"status": "open"}},
		[]string{"closed123"}},
	{"an in and a not_in compose",
		WorkflowFilter{QueryStateIn: map[string][]string{"order_id": {"123", "456"}}, QueryStateNotIn: map[string][]string{"status": {"closed"}}},
		[]string{"open123", "open456"}},
	{"two keys in one operator are ANDed",
		WorkflowFilter{QueryStateNe: map[string]string{"status": "open", "order_id": "123"}},
		[]string{"never", "upperKey", "emptyVal", "emptyKey", "odd", "upperVal", "null"}},
}

// publishStateFixture publishes stateFixtureRuns and returns name -> run id. nullOut says how to NULL a run's
// column, which is what differs between the store that is under test and the sealed one.
func publishStateFixture(t *testing.T, publish func(name string, state map[string]string) string, nullOut func(id string)) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, r := range stateFixtureRuns {
		ids[r.name] = publish(r.name, r.state)
	}
	nullOut(ids["null"])
	return ids
}

func stateFixtureIDs(ids map[string]string, names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, ids[n])
	}
	sort.Strings(out)
	return out
}

// nullOutPublishedState sets a run's query_state to SQL NULL, the state of a row that never had one written.
// The column is nullable on all three dialects and the readers have a branch for it (decodeQueryState).
func nullOutPublishedState(t *testing.T, store WorkflowStore, id string) {
	t.Helper()
	var err error
	switch s := store.(type) {
	case *PostgresStore:
		_, err = s.db.Exec(`UPDATE workflow_payloads SET query_state = NULL WHERE id = $1`, id)
	case *MySQLStore:
		_, err = s.db.Exec(`UPDATE workflow_instances SET query_state = NULL WHERE id = ?`, id)
	case *MSSQLStore:
		_, err = s.db.Exec(`UPDATE workflow_instances SET query_state = NULL WHERE id = @p1`, id)
	default:
		t.Fatalf("UNMEASURED: no way to NULL query_state on %T", store)
	}
	if err != nil {
		t.Fatalf("UNMEASURED: setting query_state to NULL for %s: %v", id, err)
	}
}

func TestAListingSelectsByStateOperators(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()

			n := 0
			ids := publishStateFixture(t, func(_ string, state map[string]string) string {
				n++
				return publishRun(t, store, "so-"+string(rune('a'+n)), state)
			}, func(id string) { nullOutPublishedState(t, store, id) })

			// The premise the whole table rests on: the NULL really is NULL, and reads as published-nothing.
			t.Run("premise: a run whose column is NULL lists with no published state", func(t *testing.T) {
				got, err := store.ListWorkflows(ctx, WorkflowFilter{IncludeState: true, Limit: 100})
				if err != nil {
					t.Fatal(err)
				}
				for _, wf := range got {
					if wf.ID == ids["null"] && (len(wf.State) != 0 || wf.StateUnreadable) {
						t.Errorf("NULL column listed as State=%v unreadable=%v, want nothing published", wf.State, wf.StateUnreadable)
					}
				}
				if len(got) != len(stateFixtureRuns) {
					t.Fatalf("listed %d runs, fixture has %d", len(got), len(stateFixtureRuns))
				}
			})

			for _, c := range stateOperatorCases {
				c := c
				t.Run(c.name, func(t *testing.T) {
					f := c.filter
					f.Limit = 100
					got, err := store.ListWorkflows(ctx, f)
					if err != nil {
						t.Fatalf("ListWorkflows: %v", err)
					}
					want := stateFixtureIDs(ids, c.want)
					if g := publishedIDs(got); !reflect.DeepEqual(g, want) && !(len(g) == 0 && len(want) == 0) {
						t.Errorf("ListWorkflows = %v, want %v", g, want)
					}
					count, err := store.CountWorkflows(ctx, f)
					if err != nil {
						t.Fatalf("CountWorkflows: %v", err)
					}
					if count != len(want) {
						t.Errorf("CountWorkflows = %d, want %d: the count and the page must see the same rows", count, len(want))
					}
				})
			}

			// The complement property, over every (key, value) the fixture makes interesting: `=` and `!=` partition
			// the runs, and `in` and `not_in` do. This is the check that fails if a negation is over a value that can
			// be NULL, whatever else is right.
			t.Run("= and != partition every run, in and not_in do too", func(t *testing.T) {
				total := len(stateFixtureRuns)
				for _, kv := range []struct{ k, v string }{
					{"status", "open"}, {"status", "closed"}, {"status", "Open"}, {"order_id", "123"},
					{"ORDER_ID", "123"}, {"note", ""}, {"note", oddStateValue}, {"", "v"}, {"nope", "x"},
				} {
					eq, err := store.CountWorkflows(ctx, WorkflowFilter{QueryState: map[string]string{kv.k: kv.v}})
					if err != nil {
						t.Fatal(err)
					}
					ne, err := store.CountWorkflows(ctx, WorkflowFilter{QueryStateNe: map[string]string{kv.k: kv.v}})
					if err != nil {
						t.Fatal(err)
					}
					if eq+ne != total {
						t.Errorf("%q=%q: = counts %d and != counts %d, which is %d, not every run (%d): a run is dropped from both sides",
							kv.k, kv.v, eq, ne, eq+ne, total)
					}
					set := []string{kv.v, "zzz"}
					in, err := store.CountWorkflows(ctx, WorkflowFilter{QueryStateIn: map[string][]string{kv.k: set}})
					if err != nil {
						t.Fatal(err)
					}
					notIn, err := store.CountWorkflows(ctx, WorkflowFilter{QueryStateNotIn: map[string][]string{kv.k: set}})
					if err != nil {
						t.Fatal(err)
					}
					if in+notIn != total {
						t.Errorf("%q in %v: in counts %d and not_in counts %d, not every run (%d)", kv.k, set, in, notIn, total)
					}
				}
			})

			t.Run("it composes with the filters that were already there and pages with the same order", func(t *testing.T) {
				got, err := store.ListWorkflows(ctx, WorkflowFilter{QueryStateNe: map[string]string{"status": "open"}, Status: "done", Limit: 100})
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 0 {
					t.Errorf("!= composed with status=done = %v, want none: the operator dropped the status filter", publishedIDs(got))
				}
				filter := WorkflowFilter{QueryStateNe: map[string]string{"status": "open"}, Limit: 3}
				seen := map[string]bool{}
				for off := 0; off < 20; off += 3 {
					filter.Offset = off
					page, err := store.ListWorkflows(ctx, filter)
					if err != nil {
						t.Fatal(err)
					}
					for _, wf := range page {
						if seen[wf.ID] {
							t.Errorf("run %s came back on two pages", wf.ID)
						}
						seen[wf.ID] = true
					}
				}
				if len(seen) != 8 {
					t.Errorf("paging != saw %d runs, want 8", len(seen))
				}
			})

			t.Run("the cap counts every form together, and a set has its own", func(t *testing.T) {
				over := WorkflowFilter{
					QueryState:      map[string]string{"a": "1"},
					QueryStateNe:    map[string]string{"b": "1"},
					QueryStateIn:    map[string][]string{"c": {"1"}},
					QueryStateNotIn: map[string][]string{"d": {"1"}, "e": {"1"}},
				}
				if _, err := store.ListWorkflows(ctx, over); !errors.Is(err, ErrQueryStateFilterTooManyPairs) {
					t.Errorf("ListWorkflows with 5 conditions across four forms: err = %v, want ErrQueryStateFilterTooManyPairs", err)
				}
				if _, err := store.CountWorkflows(ctx, over); !errors.Is(err, ErrQueryStateFilterTooManyPairs) {
					t.Errorf("CountWorkflows with 5 conditions across four forms: err = %v, want ErrQueryStateFilterTooManyPairs", err)
				}
				atCap := over
				atCap.QueryStateNotIn = map[string][]string{"d": {"1"}}
				if _, err := store.ListWorkflows(ctx, atCap); err != nil {
					t.Errorf("ListWorkflows at the cap of 4 conditions: %v", err)
				}
				vals := func(n int) []string {
					out := make([]string, n)
					for i := range out {
						out[i] = "v" + string(rune('a'+i%26)) + string(rune('a'+i/26))
					}
					return out
				}
				if _, err := store.ListWorkflows(ctx, WorkflowFilter{QueryStateIn: map[string][]string{"k": vals(MaxQueryStateFilterValues + 1)}}); !errors.Is(err, ErrQueryStateFilterTooManyValues) {
					t.Errorf("a set of %d values: err = %v, want ErrQueryStateFilterTooManyValues", MaxQueryStateFilterValues+1, err)
				}
				if _, err := store.ListWorkflows(ctx, WorkflowFilter{QueryStateNotIn: map[string][]string{"k": vals(MaxQueryStateFilterValues + 1)}}); !errors.Is(err, ErrQueryStateFilterTooManyValues) {
					t.Errorf("a not_in set of %d values: err = %v, want ErrQueryStateFilterTooManyValues", MaxQueryStateFilterValues+1, err)
				}
				for name, f := range map[string]WorkflowFilter{
					"state_in":     {QueryStateIn: map[string][]string{"k": {}}},
					"state_not_in": {QueryStateNotIn: map[string][]string{"k": nil}},
				} {
					if _, err := store.ListWorkflows(ctx, f); !errors.Is(err, ErrQueryStateFilterEmptySet) {
						t.Errorf("an empty %s set: ListWorkflows err = %v, want ErrQueryStateFilterEmptySet: it must not read as no condition, which is every run", name, err)
					}
					if _, err := store.CountWorkflows(ctx, f); !errors.Is(err, ErrQueryStateFilterEmptySet) {
						t.Errorf("an empty %s set: CountWorkflows err = %v, want ErrQueryStateFilterEmptySet", name, err)
					}
				}
				if _, err := store.ListWorkflows(ctx, WorkflowFilter{QueryStateIn: map[string][]string{"k": vals(MaxQueryStateFilterValues)}}); err != nil {
					t.Errorf("a set at the cap of %d values: %v", MaxQueryStateFilterValues, err)
				}
			})
		})
	}
}

func TestAListingCarriesPublishedStateWhenAskedAndNotOtherwise(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()

			n := 0
			ids := publishStateFixture(t, func(_ string, state map[string]string) string {
				n++
				return publishRun(t, store, "is-"+string(rune('a'+n)), state)
			}, func(id string) { nullOutPublishedState(t, store, id) })
			byID := func(wfs []WorkflowInstance) map[string]WorkflowInstance {
				m := map[string]WorkflowInstance{}
				for _, wf := range wfs {
					m[wf.ID] = wf
				}
				return m
			}

			t.Run("asked: every run carries what it published, and a run that published nothing carries nothing", func(t *testing.T) {
				got, err := store.ListWorkflows(ctx, WorkflowFilter{IncludeState: true, Limit: 100})
				if err != nil {
					t.Fatal(err)
				}
				m := byID(got)
				for _, r := range stateFixtureRuns {
					want := r.state
					if r.name == "null" {
						want = nil
					}
					gotState := m[ids[r.name]].State
					if len(want) == 0 && len(gotState) == 0 {
						continue
					}
					if !reflect.DeepEqual(gotState, want) {
						t.Errorf("run %s: State = %v, want %v", r.name, gotState, want)
					}
					if m[ids[r.name]].StateUnreadable {
						t.Errorf("run %s: StateUnreadable on a readable state", r.name)
					}
				}
				// cleat#4552: the version rides with the state it versions, on every run of the listing.
				for _, r := range stateFixtureRuns {
					if m[ids[r.name]].StateVersion == nil {
						t.Errorf("run %s: StateVersion is nil in a listing that asked for state", r.name)
					}
				}
			})

			t.Run("not asked: no run carries state, and the serialised listing has no state key at all", func(t *testing.T) {
				got, err := store.ListWorkflows(ctx, WorkflowFilter{Limit: 100})
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != len(stateFixtureRuns) {
					t.Fatalf("listed %d runs, want %d", len(got), len(stateFixtureRuns))
				}
				for _, wf := range got {
					if wf.State != nil || wf.StateUnreadable || wf.StateVersion != nil {
						t.Errorf("run %s carries State=%v unreadable=%v version=%v although it was not asked for", wf.ID, wf.State, wf.StateUnreadable, wf.StateVersion)
					}
				}
				b, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(b), `"state`) {
					t.Errorf("a listing that did not ask for state serialises a state field: every existing response must be byte-identical")
				}
			})

			t.Run("StateKeys keeps only those keys, and a key the run did not publish is absent rather than empty", func(t *testing.T) {
				got, err := store.ListWorkflows(ctx, WorkflowFilter{IncludeState: true, StateKeys: []string{"status", "nope"}, Limit: 100})
				if err != nil {
					t.Fatal(err)
				}
				m := byID(got)
				if g := m[ids["open123"]].State; !reflect.DeepEqual(g, map[string]string{"status": "open"}) {
					t.Errorf("open123 with state_keys=status,nope = %v, want only status", g)
				}
				if g := m[ids["emptyVal"]].State; len(g) != 0 {
					t.Errorf("emptyVal (published only note) with state_keys=status,nope = %v, want nothing", g)
				}
				if g := m[ids["upperKey"]].State; len(g) != 0 {
					t.Errorf("upperKey with state_keys=status = %v: a key that differs only by case is a different key", g)
				}
			})

			t.Run("it is the same page, in the same order, with or without the state", func(t *testing.T) {
				with, err := store.ListWorkflows(ctx, WorkflowFilter{IncludeState: true, Limit: 4, Offset: 2})
				if err != nil {
					t.Fatal(err)
				}
				without, err := store.ListWorkflows(ctx, WorkflowFilter{Limit: 4, Offset: 2})
				if err != nil {
					t.Fatal(err)
				}
				var a, b []string
				for _, wf := range with {
					a = append(a, wf.ID)
				}
				for _, wf := range without {
					b = append(b, wf.ID)
				}
				if !reflect.DeepEqual(a, b) {
					t.Errorf("the page differs when state is asked for: %v against %v", a, b)
				}
			})

			t.Run("it carries the state of exactly the runs a filter selects", func(t *testing.T) {
				got, err := store.ListWorkflows(ctx, WorkflowFilter{
					IncludeState: true, QueryStateIn: map[string][]string{"status": {"closed"}}, Limit: 100,
				})
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 1 || got[0].ID != ids["closed123"] || got[0].State["order_id"] != "123" || got[0].State["status"] != "closed" {
					t.Errorf("status in [closed] with state = %+v, want closed123 carrying its state", got)
				}
			})

			t.Run("the count ignores the request for state", func(t *testing.T) {
				c1, err := store.CountWorkflows(ctx, WorkflowFilter{IncludeState: true, StateKeys: []string{"status"}})
				if err != nil {
					t.Fatal(err)
				}
				c2, err := store.CountWorkflows(ctx, WorkflowFilter{})
				if err != nil {
					t.Fatal(err)
				}
				if c1 != c2 {
					t.Errorf("CountWorkflows = %d with IncludeState, %d without", c1, c2)
				}
			})
		})
	}
}

// On a deployment that seals query_state the database cannot match anything in the column, so the operators
// are answered in the worker over a window (cleat#3775 part 2). The hazard here is specific to the
// operators: a NEGATION sent to the database over ciphertext is true of every run, so the SQL path must
// REFUSE them under sealing, and the window search must take them off the statement before it runs.
func TestAnOperatorOnASealedDeploymentIsRefusedByTheDatabaseAndAnsweredInTheWindow(t *testing.T) {
	db := testDB(t)
	t.Cleanup(func() { db.Close() })
	t.Cleanup(func() { testutil.CleanupPostgresTestData(t, db) })
	store := sealedStore(t, db, DefaultTenantUUID)
	deployFaultTestDef(t, store)
	ctx := context.Background()

	n := 0
	ids := publishStateFixture(t, func(_ string, state map[string]string) string {
		n++
		return publishRunAs(t, store, DefaultTenantUUID, "test", "sw-"+string(rune('a'+n)), state)
	}, func(id string) {
		if _, err := db.Exec(`UPDATE workflow_payloads SET query_state = NULL WHERE id = $1`, id); err != nil {
			t.Fatalf("UNMEASURED: NULLing query_state: %v", err)
		}
	})
	onDiskIsSealed(t, db, ids["open123"])

	t.Run("the SQL listing and count refuse every operator, rather than answering from ciphertext", func(t *testing.T) {
		for _, f := range []WorkflowFilter{
			{QueryStateNe: map[string]string{"status": "open"}},
			{QueryStateIn: map[string][]string{"status": {"open"}}},
			{QueryStateNotIn: map[string][]string{"status": {"open"}}},
		} {
			if _, err := store.ListWorkflows(ctx, f); !errors.Is(err, ErrQueryStateFilterUnavailableUnderEncryption) {
				t.Errorf("ListWorkflows(%+v): err = %v, want ErrQueryStateFilterUnavailableUnderEncryption: a negation over ciphertext is true of every run", f, err)
			}
			if _, err := store.CountWorkflows(ctx, f); !errors.Is(err, ErrQueryStateFilterUnavailableUnderEncryption) {
				t.Errorf("CountWorkflows(%+v): err = %v, want ErrQueryStateFilterUnavailableUnderEncryption", f, err)
			}
		}
	})

	t.Run("the window search answers each operator case exactly as the SQL does on a plaintext store", func(t *testing.T) {
		for _, c := range stateOperatorCases {
			c := c
			t.Run(c.name, func(t *testing.T) {
				f := c.filter
				f.Limit = 100
				res, err := store.SearchQueryStateWindow(ctx, f, 100)
				if err != nil {
					t.Fatal(err)
				}
				want := stateFixtureIDs(ids, c.want)
				if got := publishedIDs(res.Runs); !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
					t.Errorf("runs = %v, want %v", got, want)
				}
				if res.Matched != len(want) || res.Unreadable != 0 || res.Exhausted {
					t.Errorf("matched=%d unreadable=%d exhausted=%v, want %d, 0, false", res.Matched, res.Unreadable, res.Exhausted, len(want))
				}
			})
		}
	})

	t.Run("it carries the decrypted state of the runs it found, and none when not asked", func(t *testing.T) {
		f := WorkflowFilter{QueryStateIn: map[string][]string{"status": {"closed"}}, Limit: 100}
		bare, err := store.SearchQueryStateWindow(ctx, f, 100)
		if err != nil || len(bare.Runs) != 1 || bare.Runs[0].State != nil {
			t.Fatalf("without IncludeState: %+v (err=%v), want one run carrying no state", bare, err)
		}
		f.IncludeState = true
		with, err := store.SearchQueryStateWindow(ctx, f, 100)
		if err != nil || len(with.Runs) != 1 || !reflect.DeepEqual(with.Runs[0].State, map[string]string{"order_id": "123", "status": "closed"}) {
			t.Errorf("with IncludeState: %+v (err=%v), want closed123's decrypted state", with, err)
		}
		f.StateKeys = []string{"order_id"}
		keyed, err := store.SearchQueryStateWindow(ctx, f, 100)
		if err != nil || len(keyed.Runs) != 1 || !reflect.DeepEqual(keyed.Runs[0].State, map[string]string{"order_id": "123"}) {
			t.Errorf("with StateKeys=order_id: %+v (err=%v), want only order_id", keyed, err)
		}
	})

	t.Run("a plain listing decrypts the state it was asked for, and flags one that will not open instead of calling it empty", func(t *testing.T) {
		got, err := store.ListWorkflows(ctx, WorkflowFilter{IncludeState: true, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, wf := range got {
			if wf.ID == ids["open123"] && !reflect.DeepEqual(wf.State, map[string]string{"order_id": "123", "status": "open"}) {
				t.Errorf("open123 listed with State=%v, want its decrypted state", wf.State)
			}
		}
		if _, err := db.Exec(`UPDATE workflow_payloads SET query_state = to_jsonb(md5('a') || md5('b')) WHERE id = $1`, ids["open123"]); err != nil {
			t.Fatalf("UNMEASURED: could not damage a sealed value: %v", err)
		}
		got, err = store.ListWorkflows(ctx, WorkflowFilter{IncludeState: true, Limit: 100})
		if err != nil {
			t.Fatalf("one unreadable run must not fail the listing: %v", err)
		}
		for _, wf := range got {
			if wf.ID == ids["open123"] && (len(wf.State) != 0 || !wf.StateUnreadable) {
				t.Errorf("open123 with a damaged state listed as State=%v unreadable=%v, want no state and StateUnreadable: 'published nothing' and 'could not read' must differ", wf.State, wf.StateUnreadable)
			}
			if wf.ID == ids["closed123"] && wf.StateUnreadable {
				t.Errorf("closed123 flagged unreadable: the flag leaked to a readable run")
			}
		}
	})
}

// The byte budget is enforced by the SCAN, not after it. A listing that asked for state and passed the budget
// stops at the run that crossed it, so a page of large state is never read whole into memory just to be refused.
// What shows it is Runs on the error: the number of runs the store had read when it stopped. A store that read
// the whole page and counted afterwards would report all of them.
func TestAListingStopsScanningStateAtTheByteBudget(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()

			big := strings.Repeat("x", 600<<10) // 600 KiB a run
			const runs = 6
			for i := 0; i < runs; i++ {
				publishRun(t, store, "bb-"+string(rune('a'+i)), map[string]string{"blob": big})
			}

			t.Run("over the budget it stops at the run that passes it", func(t *testing.T) {
				_, err := store.ListWorkflows(ctx, WorkflowFilter{IncludeState: true, MaxStateBytes: 1 << 20, Limit: 100})
				var tl *ListedStateTooLargeError
				if !errors.As(err, &tl) {
					t.Fatalf("err = %v, want a *ListedStateTooLargeError", err)
				}
				if tl.Runs != 2 || tl.Limit != 1<<20 {
					t.Errorf("stopped after %d runs against a %d-byte budget, want 2 and %d: 600 KiB is under 1 MiB and two are over, and a store that read the whole page of %d would say %d",
						tl.Runs, tl.Limit, 1<<20, runs, runs)
				}
			})

			t.Run("under the budget it returns the whole page", func(t *testing.T) {
				got, err := store.ListWorkflows(ctx, WorkflowFilter{IncludeState: true, MaxStateBytes: 8 << 20, Limit: 100})
				if err != nil || len(got) != runs {
					t.Fatalf("listed %d runs, err = %v, want %d", len(got), err, runs)
				}
				for _, wf := range got {
					if len(wf.State["blob"]) != len(big) {
						t.Errorf("run %s carries %d bytes of its state, want %d", wf.ID, len(wf.State["blob"]), len(big))
					}
				}
			})

			t.Run("the budget applies to state, and a listing that did not ask for it reads none", func(t *testing.T) {
				got, err := store.ListWorkflows(ctx, WorkflowFilter{MaxStateBytes: 1, Limit: 100})
				if err != nil || len(got) != runs {
					t.Fatalf("a listing with no IncludeState: %d runs, err = %v, want %d and no error", len(got), err, runs)
				}
			})

			t.Run("StateKeys that select nothing cost nothing", func(t *testing.T) {
				got, err := store.ListWorkflows(ctx, WorkflowFilter{IncludeState: true, StateKeys: []string{"other"}, MaxStateBytes: 1, Limit: 100})
				if err != nil || len(got) != runs {
					t.Fatalf("%d runs, err = %v, want %d: the budget counts what is returned, after the keys are chosen", len(got), err, runs)
				}
			})
		})
	}
}
