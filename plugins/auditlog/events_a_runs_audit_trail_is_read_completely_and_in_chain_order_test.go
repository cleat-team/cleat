package auditlog

// cleat#4543 slice 1: GET /audit/events reads one run's audit trail (run_id), applies
// user_id, and pages in the chain's own order (seq, newest first) with a cursor.
//
// Every test runs on the real store of each dialect (forEachChainDialect) and gives a second
// tenant rows of its own. A failure message prints a status, ids and counts, never a row's
// metadata and never a raw 200 body.
//
// File name ordering (cleat#982). The predicate: the package's first PostgreSQL testutil.TestDB
// call must come before the first shared-chain build.
//   - READ engine/testutil/schema.go:548-552: TestDB samples foreign sessions once per process,
//     then refuses (RefuseIfForeignSessionsAtStart) if another client is attached.
//   - READ plugins/auditlog/chain_db_test.go (TestMain, sharedChainEnv, buildChainEnv): the
//     shared chain environment holds an untagged admin connection open until the package ends,
//     so that connection counts as foreign if it is opened before the sample. This file requests
//     the shared environment (and builds it if it runs first or alone).
//   - MEASURED: named a_runs_..., this file ran first and made the three tests in a_v1_*, a_v3_*
//     and audit_rows_* fail in CI job Plugin Migrations on bfe3dacb, with the line
//     "cleat#982: another client is already attached to the postgres test database".
//     Sorting after those files fixed it (Plugin Migrations on 3f85051b, job 143714520424, passed).
//

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// gotEvent is the part of an element these tests read. The tags are explicit: encoding/json
// does not ignore underscores, so an untagged UserID would not bind "user_id".
type gotEvent struct {
	ID         string `json:"id"`
	Seq        *int64 `json:"seq"`
	UserID     string `json:"user_id"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	StatusCode int    `json:"status_code"`
}

// getEvents is getAs plus the response header the cursor travels in. On a status other than
// 200 it returns the body (an error text) and no events.
func getEvents(e *chainEnv, p *Plugin, tenant uuid.UUID, target string) (code int, evs []gotEvent, errBody, next string) {
	e.t.Helper()
	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		e.t.Fatal(err)
	}
	req := httptest.NewRequest("GET", target, nil)
	req = req.WithContext(auth.WithTenantID(req.Context(), tenant))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return rec.Code, nil, strings.TrimSpace(rec.Body.String()), ""
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &evs); err != nil {
		e.t.Fatalf("%s: the answer is not a JSON array of events: %v", target, err)
	}
	if rec.Body.Len() > 0 && strings.TrimSpace(rec.Body.String()) == "null" {
		e.t.Fatalf("%s: answered null, want an array", target)
	}
	return rec.Code, evs, "", rec.Header().Get("X-Next-Cursor")
}

// mustGet is getEvents for a request that must answer 200.
func mustGet(e *chainEnv, p *Plugin, tenant uuid.UUID, target string) ([]gotEvent, string) {
	e.t.Helper()
	code, evs, errBody, next := getEvents(e, p, tenant, target)
	if code != 200 {
		e.t.Fatalf("%s: status %d (%s)", target, code, errBody)
	}
	return evs, next
}

func idsOf(evs []gotEvent) []string {
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		out = append(out, ev.ID)
	}
	return out
}

// checkExactlyOnce reports, with t.Errorf, every id of want that is missing and every id that
// is repeated or not wanted, by name and with its count. Call it BEFORE any order assertion:
// a mutant that repeats rows and breaks the order then shows the repeat.
func checkExactlyOnce(t *testing.T, label string, want []string, got []gotEvent) bool {
	t.Helper()
	count := map[string]int{}
	for _, ev := range got {
		count[ev.ID]++
	}
	wanted := map[string]bool{}
	ok := true
	for _, id := range want {
		wanted[id] = true
		if count[id] != 1 {
			ok = false
			t.Errorf("%s: row %s returned %d times, want exactly once", label, id, count[id])
		}
	}
	for id, n := range count {
		if !wanted[id] {
			ok = false
			t.Errorf("%s: row %s returned %d times but is not one of the %d wanted", label, id, n, len(want))
		}
	}
	if len(got) != len(want) {
		ok = false
		t.Errorf("%s: %d rows returned, want %d", label, len(got), len(want))
	}
	return ok
}

func eventsAppend(e *chainEnv, p *Plugin, ev chainEvent) string {
	e.t.Helper()
	ev.id = uuid.New()
	if err := p.appendChained(plugin.ForTenant(context.Background(), ev.tenantID), ev); err != nil {
		e.t.Fatalf("append: %v", err)
	}
	return ev.id.String()
}

// workflowRow appends a record_event row of a run.
func workflowRow(e *chainEnv, p *Plugin, tenant uuid.UUID, run, typ string) string {
	e.t.Helper()
	return eventsAppend(e, p, chainEvent{tenantID: tenant, userID: run, method: workflowEventMethod, path: typ, statusCode: 0})
}

// requestRow appends a row an HTTP request would write.
func requestRow(e *chainEnv, p *Plugin, tenant uuid.UUID, user, method, path string) string {
	e.t.Helper()
	return eventsAppend(e, p, chainEvent{tenantID: tenant, userID: user, method: method, path: path, statusCode: 200})
}

// tsLiteral writes an instant as a literal each dialect reads back exactly.
func tsLiteral(d plugin.Dialect, t time.Time) string {
	t = t.UTC()
	switch d {
	case plugin.DialectMySQL:
		return "'" + t.Format("2006-01-02 15:04:05.000000") + "'"
	case plugin.DialectMSSQL:
		return "'" + t.Format("2006-01-02T15:04:05.000") + "+00:00'"
	default:
		return "'" + t.Format("2006-01-02 15:04:05.000000") + "+00'"
	}
}

// seedPreChain inserts n rows as they were written before the chain existed (no seq), in
// multi-row INSERTs of 100. Within one batch every row has the SAME timestamp, so the
// (timestamp, id) tie-break decides the order inside the batch. Batches are 1 to 10 days
// old, inside the retention window. Only the id is bound (100 parameters a statement, under
// SQL Server's limits); the tenant is a literal because a repeated $1 would not bind on MySQL.
func seedPreChain(e *chainEnv, tenant uuid.UUID, n int, idsOut *[]string) {
	e.t.Helper()
	for done, batch := 0, 0; done < n; batch++ {
		size := min(100, n-done)
		at := time.Now().Add(-time.Duration(1+batch%10) * 24 * time.Hour).Truncate(time.Second)
		var tuples []string
		var args []any
		for i := 0; i < size; i++ {
			id := uuid.NewString()
			*idsOut = append(*idsOut, id)
			args = append(args, id)
			tuples = append(tuples, fmt.Sprintf(`($%d, '%s', %s, 'GET', '/legacy', 200, 'old', '10.0.0.9', 'legacy-agent', 1)`,
				i+1, tenant, tsLiteral(e.d.dialect, at)))
		}
		got := e.exec(tenant, `INSERT INTO audit_events (id, tenant_id, timestamp, method, path, status_code, user_id, ip_address, user_agent, duration_ms) VALUES `+
			strings.Join(tuples, ","), args...)
		if got != int64(size) {
			e.t.Fatalf("pre-chain batch changed %d rows, want %d", got, size)
		}
		done += size
	}
}

func notIn(t *testing.T, label string, evs []gotEvent, banned map[string]string) {
	t.Helper()
	for _, ev := range evs {
		if what, bad := banned[ev.ID]; bad {
			t.Errorf("%s: returned row %s, which is %s", label, ev.ID, what)
		}
	}
}

func TestEventsRunIDReturnsExactlyThatRunsEvents(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant, other := uuid.New(), uuid.New()
		runA, runB := "run-"+uuid.NewString(), "run-"+uuid.NewString()
		suffix := uuid.NewString()[:8]
		upper, lower, spaced := "Order-"+suffix, "order-"+suffix, "Order-"+suffix+" "

		var a []string
		a = append(a, workflowRow(e, p, tenant, runA, "t1"))
		bRows := []string{workflowRow(e, p, tenant, runB, "t1")}
		a = append(a, workflowRow(e, p, tenant, runA, "t2"))
		bRows = append(bRows, workflowRow(e, p, tenant, runB, "t2"))
		a = append(a, workflowRow(e, p, tenant, runA, "t3"))
		bRows = append(bRows, workflowRow(e, p, tenant, runB, "t3"))
		req1 := requestRow(e, p, tenant, "key:k1", "GET", "/api/x")
		req2 := requestRow(e, p, tenant, "key:k1", "POST", "/api/y")
		reqA := requestRow(e, p, tenant, runA, "GET", "/api/z") // a request row whose user_id looks like run A
		wUpper := workflowRow(e, p, tenant, upper, "t1")
		wLower := workflowRow(e, p, tenant, lower, "t1")
		wSpaced := workflowRow(e, p, tenant, spaced, "t1")
		// The other tenant has run A too, with fresh row ids.
		var otherA []string
		for _, typ := range []string{"t1", "t2", "t3"} {
			otherA = append(otherA, workflowRow(e, p, other, runA, typ))
		}

		banned := map[string]string{reqA: "a request row whose user_id is the run id", req1: "a request row", req2: "a request row"}
		for _, id := range bRows {
			banned[id] = "run B's"
		}
		for _, id := range otherA {
			banned[id] = "the other tenant's run A"
		}

		got, _ := mustGet(e, p, tenant, "/audit/events?"+url.Values{"run_id": {runA}}.Encode())
		checkExactlyOnce(t, "run_id=A", a, got)
		notIn(t, "run_id=A", got, banned)

		got, _ = mustGet(e, p, tenant, "/audit/events?"+url.Values{"run_id": {runA}, "path": {"t2"}}.Encode())
		checkExactlyOnce(t, "run_id=A&path=t2", a[1:2], got)

		got, _ = mustGet(e, p, tenant, "/audit/events?run_id=nope")
		if len(got) != 0 {
			t.Errorf("run_id=nope returned %d rows, want 0", len(got))
		}
		// A present but empty run_id filters (a workflow row's user_id is never empty); it is not
		// "absent", which would answer the tenant's whole log.
		got, _ = mustGet(e, p, tenant, "/audit/events?run_id=")
		if len(got) != 0 {
			t.Errorf("run_id= returned %d rows, want 0", len(got))
		}
		// And the unfiltered request is not empty, so the two answers above are not a broken fixture.
		if all, _ := mustGet(e, p, tenant, "/audit/events"); len(all) < 12 {
			t.Errorf("the tenant's unfiltered answer has %d rows, want at least 12", len(all))
		}

		// Exactness. PostgreSQL compares exactly. MySQL and SQL Server compare under the
		// column's collation, which is measured here and logged, not asserted.
		got, _ = mustGet(e, p, tenant, "/audit/events?"+url.Values{"run_id": {upper}}.Encode())
		if e.d.dialect == plugin.DialectPostgres {
			checkExactlyOnce(t, "run_id=Order (exact)", []string{wUpper}, got)
		} else {
			n := map[string]int{wUpper: 0, wLower: 0, wSpaced: 0}
			for _, ev := range got {
				n[ev.ID]++
			}
			t.Logf("run_id=Order-1 matched %d rows (Order-1: %d, order-1: %d, Order-1<space>: %d) on %s; this is a measurement of the column collation, not an assertion",
				len(got), n[wUpper], n[wLower], n[wSpaced], e.d.name)
		}
	})
}

func TestEventsUserIDFilterIsApplied(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant, other := uuid.New(), uuid.New()
		run := "run-" + uuid.NewString()

		k1 := []string{requestRow(e, p, tenant, "key:k1", "GET", "/a"), requestRow(e, p, tenant, "key:k1", "POST", "/b")}
		k2 := []string{requestRow(e, p, tenant, "key:k2", "GET", "/a"), requestRow(e, p, tenant, "key:k2", "GET", "/b")}
		runRows := []string{workflowRow(e, p, tenant, run, "t1"), workflowRow(e, p, tenant, run, "t2")}
		nobody := requestRow(e, p, tenant, "", "GET", "/public")
		otherK1 := []string{requestRow(e, p, other, "key:k1", "GET", "/a"), requestRow(e, p, other, "key:k1", "GET", "/b")}

		banned := map[string]string{}
		for _, id := range otherK1 {
			banned[id] = "the other tenant's"
		}

		got, _ := mustGet(e, p, tenant, "/audit/events?"+url.Values{"user_id": {"key:k1"}}.Encode())
		checkExactlyOnce(t, "user_id=key:k1", k1, got)
		notIn(t, "user_id=key:k1", got, banned)
		for _, id := range append(append([]string{}, k2...), runRows...) {
			banned[id] = "another user's"
		}

		got, _ = mustGet(e, p, tenant, "/audit/events?"+url.Values{"user_id": {run}}.Encode())
		checkExactlyOnce(t, "user_id=<run>", runRows, got)

		// A present but empty user_id filters: the rows nobody vouched for, not the whole log.
		got, _ = mustGet(e, p, tenant, "/audit/events?user_id=")
		checkExactlyOnce(t, "user_id=", []string{nobody}, got)

		// Positive control: the other tenant gets its own rows for the same user.
		got, _ = mustGet(e, p, other, "/audit/events?"+url.Values{"user_id": {"key:k1"}}.Encode())
		checkExactlyOnce(t, "other tenant, user_id=key:k1", otherK1, got)
	})
}

func TestEventsRunIDOfAnotherTenantIsEmpty(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant, other := uuid.New(), uuid.New()
		runA, runB, runC := "run-"+uuid.NewString(), "run-"+uuid.NewString(), "run-"+uuid.NewString()

		var a []string
		for _, typ := range []string{"t1", "t2", "t3"} {
			a = append(a, workflowRow(e, p, tenant, runA, typ))
		}
		workflowRow(e, p, tenant, runB, "t1")
		workflowRow(e, p, tenant, runB, "t2")
		requestRow(e, p, tenant, "key:k1", "GET", "/a")
		requestRow(e, p, tenant, "key:k1", "GET", "/b")
		// The other tenant has nothing named A.
		workflowRow(e, p, other, runC, "t1")
		workflowRow(e, p, other, runC, "t2")
		requestRow(e, p, other, "key:k9", "GET", "/a")
		requestRow(e, p, other, "key:k9", "GET", "/b")

		target := "/audit/events?" + url.Values{"run_id": {runA}}.Encode()
		if got, _ := mustGet(e, p, other, target); len(got) != 0 {
			t.Errorf("the other tenant asking for run A got %d rows, want 0: %v", len(got), idsOf(got))
		}
		// The positive control: the owner gets its rows, so the empty answer is a refusal.
		got, _ := mustGet(e, p, tenant, target)
		checkExactlyOnce(t, "owner asking for run A", a, got)
	})
}

// This test is the change in order: GET /audit/events answered in timestamp order before
// cleat#4543 and answers in seq order now, so a retried event appears where it was appended.
func TestEventsAreInSeqOrderNotTimestampOrder(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant, other := uuid.New(), uuid.New()
		base := time.Now().Add(-time.Hour).Truncate(time.Second)
		// Append order 1..6; the timestamps are a permutation of it, as a retried event makes.
		offsets := []int{10, 50, 20, 60, 5, 40}
		var appended []string
		for i, off := range offsets {
			id := uuid.New()
			ev := chainEvent{tenantID: tenant, id: id, ts: base.Add(time.Duration(off) * time.Second),
				method: "GET", path: fmt.Sprintf("/p%d", i), statusCode: 200}
			if err := p.appendChained(plugin.ForTenant(context.Background(), tenant), ev); err != nil {
				t.Fatal(err)
			}
			appended = append(appended, id.String())
		}
		for i := 0; i < 3; i++ {
			requestRow(e, p, other, "key:o", "GET", "/o")
		}

		wantOrder := make([]string, len(appended))
		for i, id := range appended {
			wantOrder[len(appended)-1-i] = id
		}
		// The fixture must disagree, or the test proves nothing: by timestamp, newest first.
		byTS := make([]int, len(offsets))
		for i := range byTS {
			byTS[i] = i
		}
		sort.Slice(byTS, func(i, j int) bool { return offsets[byTS[i]] > offsets[byTS[j]] })
		sameOrder := true
		for i, idx := range byTS {
			if appended[idx] != wantOrder[i] {
				sameOrder = false
			}
		}
		if sameOrder {
			t.Fatal("the fixture's timestamp order equals its append order, so it cannot tell the two apart")
		}

		got, _ := mustGet(e, p, tenant, "/audit/events")
		if !checkExactlyOnce(t, "no new parameter", appended, got) {
			return
		}
		for i, id := range idsOf(got) {
			if id != wantOrder[i] {
				t.Errorf("position %d is row %s, want %s (the reverse of the append order)", i, id, wantOrder[i])
			}
		}
		for i, ev := range got {
			if ev.Seq == nil {
				t.Errorf("position %d has no seq", i)
				continue
			}
			if i > 0 && got[i-1].Seq != nil && *got[i-1].Seq <= *ev.Seq {
				t.Errorf("seq not strictly descending at position %d: %d then %d", i, *got[i-1].Seq, *ev.Seq)
			}
		}
	})
}

func TestEventsReturnARowWhoseOptionalColumnsAreNull(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant, other := uuid.New(), uuid.New()
		c1 := requestRow(e, p, tenant, "key:k1", "GET", "/a")
		c2 := requestRow(e, p, tenant, "key:k1", "GET", "/b")
		requestRow(e, p, other, "key:o", "GET", "/o")
		nullID := uuid.NewString()
		e.mustChange(tenant, `INSERT INTO audit_events (id, tenant_id, timestamp, method, path)
			VALUES ($1, $2, `+tsLiteral(e.d.dialect, time.Now().Add(-48*time.Hour))+`, 'GET', '/null-row')`, nullID, tenant.String())

		got, next := mustGet(e, p, tenant, "/audit/events")
		if !checkExactlyOnce(t, "no limit", []string{c2, c1, nullID}, got) {
			return
		}
		if got[2].ID != nullID || got[2].StatusCode != 0 || got[2].UserID != "" || got[2].Seq != nil {
			t.Errorf("the NULL row is %+v, want the last element, status_code 0, user_id \"\", seq null", got[2])
		}
		if next != "" {
			t.Errorf("a header on a page that holds everything")
		}

		page1, next := mustGet(e, p, tenant, "/audit/events?limit=2")
		checkExactlyOnce(t, "limit=2, page 1", []string{c2, c1}, page1)
		if next == "" {
			t.Fatalf("no X-Next-Cursor on page 1, so the NULL row would never be read")
		}
		page2, next2 := mustGet(e, p, tenant, "/audit/events?"+url.Values{"limit": {"2"}, "cursor": {next}}.Encode())
		checkExactlyOnce(t, "limit=2, page 2", []string{nullID}, page2)
		if next2 != "" {
			t.Errorf("a header after the last page")
		}
	})
}

func TestEventsKeepTheirLimitRules(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant, other := uuid.New(), uuid.New()
		var all, theirs []string
		all = append(all, requestRow(e, p, tenant, "key:k1", "GET", "/a"), requestRow(e, p, tenant, "key:k1", "GET", "/b"))
		seedPreChain(e, tenant, 1000, &all)
		for i := 0; i < 5; i++ {
			theirs = append(theirs, requestRow(e, p, other, "key:o", "GET", "/o"))
		}
		banned := map[string]string{}
		for _, id := range theirs {
			banned[id] = "the other tenant's"
		}

		for _, c := range []struct {
			target string
			want   int
		}{
			{"/audit/events", 100}, {"/audit/events?limit=abc", 100}, {"/audit/events?limit=0", 100},
			{"/audit/events?limit=-1", 100}, {"/audit/events?limit=5000", 1000}, {"/audit/events?limit=2", 2},
		} {
			got, next := mustGet(e, p, tenant, c.target)
			if len(got) != c.want {
				t.Errorf("%s returned %d rows, want %d (header %q)", c.target, len(got), c.want, next)
			}
			if next == "" {
				t.Errorf("%s: no X-Next-Cursor although %d rows remain", c.target, len(all)-len(got))
			}
			notIn(t, c.target, got, banned)
		}
		got, next := mustGet(e, p, other, "/audit/events")
		checkExactlyOnce(t, "other tenant, no limit", theirs, got)
		if next != "" {
			t.Errorf("a header on a page that holds the other tenant's whole log")
		}
	})
}

func TestEventsPageInChainOrderWithACursor(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant, other := uuid.New(), uuid.New()
		runA := "run-" + uuid.NewString()
		base := time.Now().Add(-2 * time.Hour).Truncate(time.Second)

		// 247 chained rows. Timestamps come in groups of 3 equal values, and every 7th append
		// carries a timestamp older than its predecessor's, so seq and timestamp disagree.
		var want, runRows, getRows []string
		for i := 0; i < 247; i++ {
			ts := base.Add(time.Duration(i/3) * time.Second)
			if i%7 == 0 && i > 0 {
				ts = ts.Add(-50 * time.Second)
			}
			ev := chainEvent{tenantID: tenant, id: uuid.New(), ts: ts, userID: "key:k1", method: "GET", path: "/p", statusCode: 200}
			switch {
			case i%50 == 10:
				ev.method, ev.userID, ev.path, ev.statusCode = workflowEventMethod, runA, "evt", 0
			case i%2 == 1:
				ev.method = "POST"
			}
			if err := p.appendChained(plugin.ForTenant(context.Background(), tenant), ev); err != nil {
				t.Fatal(err)
			}
			id := ev.id.String()
			want = append(want, id)
			if ev.method == workflowEventMethod {
				runRows = append(runRows, id)
			}
			if ev.method == "GET" {
				getRows = append(getRows, id)
			}
		}
		seedPreChain(e, tenant, 3, &want)
		getRows = append(getRows, want[247:]...) // the pre-chain rows are GETs too
		// The other tenant: 20 chained rows, 5 of them workflow rows of the SAME run id.
		banned := map[string]string{}
		for i := 0; i < 20; i++ {
			var id string
			if i%4 == 0 {
				id = workflowRow(e, p, other, runA, "evt")
			} else {
				id = requestRow(e, p, other, "key:k1", "GET", "/p")
			}
			banned[id] = "the other tenant's"
		}
		if len(want) != 250 {
			t.Fatalf("fixture has %d rows, want 250", len(want))
		}

		// The reference order: one request that holds everything.
		ref, next := mustGet(e, p, tenant, "/audit/events?limit=1000")
		if !checkExactlyOnce(t, "limit=1000", want, ref) {
			return
		}
		if next != "" {
			t.Errorf("limit=1000 over 250 rows set a header")
		}
		prev := int64(1 << 62)
		for i, ev := range ref {
			if i < 247 {
				if ev.Seq == nil {
					t.Errorf("position %d has no seq", i)
					break
				}
				if *ev.Seq >= prev {
					t.Errorf("position %d: seq %d is not below the one before it (%d)", i, *ev.Seq, prev)
					break
				}
				prev = *ev.Seq
			} else if ev.Seq != nil {
				t.Errorf("position %d (pre-chain) has seq %d, want null", i, *ev.Seq)
			}
		}

		// walk follows the cursor until there is none and returns every page.
		walk := func(label, params string, limit int) (pages [][]gotEvent) {
			cursor := ""
			for n := 0; n < 100; n++ {
				v, _ := url.ParseQuery(params)
				v.Set("limit", fmt.Sprint(limit))
				if cursor != "" {
					v.Set("cursor", cursor)
				}
				evs, next := mustGet(e, p, tenant, "/audit/events?"+v.Encode())
				pages = append(pages, evs)
				notIn(t, label, evs, banned)
				if next == "" {
					return pages
				}
				cursor = next
			}
			t.Fatalf("%s: still paging after 100 pages", label)
			return nil
		}
		flatten := func(pages [][]gotEvent) (out []gotEvent) {
			for _, pg := range pages {
				out = append(out, pg...)
			}
			return out
		}

		for _, limit := range []int{100, 50} {
			label := fmt.Sprintf("limit=%d", limit)
			pages := walk(label, "", limit)
			flat := flatten(pages)
			if !checkExactlyOnce(t, label, want, flat) {
				continue
			}
			for i, ev := range flat {
				if ev.ID != ref[i].ID {
					t.Errorf("%s: position %d is %s, the unpaged order has %s", label, i, ev.ID, ref[i].ID)
					break
				}
			}
			wantPages := 3
			if limit == 50 {
				wantPages = 5
			}
			if len(pages) != wantPages {
				t.Errorf("%s: %d pages, want %d", label, len(pages), wantPages)
			}
			if last := pages[len(pages)-1]; limit == 100 && len(last) != 50 {
				t.Errorf("%s: the last page has %d rows, want 50", label, len(last))
			}
		}

		// A cursor keeps the filter on every page.
		pages := walk("run_id with cursor", url.Values{"run_id": {runA}}.Encode(), 2)
		if flat := flatten(pages); checkExactlyOnce(t, "run_id with cursor", runRows, flat) && len(pages) != 3 {
			t.Errorf("run_id with cursor: %d pages of 2, want 3", len(pages))
		}
		checkExactlyOnce(t, "method=GET with cursor", getRows, flatten(walk("method=GET", "method=GET", 7)))

		// A second tenant whose pre-chain rows share one timestamp: the (timestamp, id)
		// tie-break must carry the cursor across a boundary inside that group.
		t2, o2 := uuid.New(), uuid.New()
		var w2 []string
		w2 = append(w2, requestRow(e, p, t2, "key:k1", "GET", "/c2"), requestRow(e, p, t2, "key:k1", "GET", "/c1"))
		seedPreChain(e, t2, 3, &w2)
		requestRow(e, p, o2, "key:k1", "GET", "/o")
		requestRow(e, p, o2, "key:k1", "GET", "/o")
		var got2 []gotEvent
		cursor, sizes := "", []int{}
		for n := 0; n < 10; n++ {
			v := url.Values{"limit": {"2"}}
			if cursor != "" {
				v.Set("cursor", cursor)
			}
			evs, nx := mustGet(e, p, t2, "/audit/events?"+v.Encode())
			got2, sizes = append(got2, evs...), append(sizes, len(evs))
			if nx == "" {
				break
			}
			cursor = nx
		}
		checkExactlyOnce(t, "t2 limit=2", w2, got2)
		if fmt.Sprint(sizes) != "[2 2 1]" {
			t.Errorf("t2 limit=2: page sizes %v, want [2 2 1]", sizes)
		}
		full, _ := mustGet(e, p, t2, "/audit/events")
		for i := range full {
			if i < len(got2) && full[i].ID != got2[i].ID {
				t.Errorf("t2: position %d is %s paged and %s unpaged", i, got2[i].ID, full[i].ID)
				break
			}
		}

		// Bad cursors are 400, with the stated reasons, sent through url.Values (a literal
		// %%% would not reach the parser: it would read as no cursor at all).
		_, firstNext := mustGet(e, p, tenant, "/audit/events?limit=2")
		for name, c := range map[string]string{
			"not base64":    "%%%",
			"junk":          base64.RawURLEncoding.EncodeToString([]byte("junk")),
			"export cursor": base64.RawURLEncoding.EncodeToString([]byte("c:5")),
		} {
			code, _, body, _ := getEvents(e, p, tenant, "/audit/events?"+url.Values{"cursor": {c}}.Encode())
			if code != 400 || !strings.Contains(body, "cursor is not one GET /audit/events issued") {
				t.Errorf("%s cursor: status %d (%s), want 400 with the malformed-cursor text", name, code, body)
			}
		}
		code, _, body, _ := getEvents(e, p, other, "/audit/events?"+url.Values{"cursor": {firstNext}}.Encode())
		if code != 400 || !strings.Contains(body, "cursor was issued to another tenant") {
			t.Errorf("another tenant's cursor: status %d (%s), want 400 with the other-tenant text", code, body)
		}
		if code, _, body, _ = getEvents(e, p, tenant, "/audit/events?"+url.Values{"cursor": {firstNext}}.Encode()); code != 200 {
			t.Errorf("the tenant's own cursor: status %d (%s), want 200", code, body)
		}
	})
}
