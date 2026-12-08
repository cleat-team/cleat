package auditlog

// S2 (cleat#4543): GET /audit/events reads one stream, chosen per filter, and a domain
// read follows with the access chain's pre-split workflow rows. The cursor names the chain
// it was issued on.
//
// These tests write domain rows through the real append path (chainEvent{stream:
// streamDomain}) and fill run_id by UPDATE -- run_id is outside the row hash, so the row
// still verifies. Since S3 record_event is a production writer of the domain chain, and the
// tests at the end of this file use it. The pre-split access rows that have no seq are
// inserted directly, because that is the shape the chain's migration left behind.

import (
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// domainRunRow appends a domain chained row for a run and records the run's id in the
// run_id column. run_id is not part of the hash, so the UPDATE cannot break verification.
func domainRunRow(e *chainEnv, p *Plugin, tenant uuid.UUID, run, typ, userID string) string {
	e.t.Helper()
	id := eventsAppend(e, p, chainEvent{
		tenantID: tenant, stream: streamDomain, userID: userID,
		method: workflowEventMethod, path: typ, statusCode: 0,
	})
	e.mustChange(tenant, `UPDATE audit_events SET run_id = $1 WHERE tenant_id = $2 AND id = $3`,
		run, tenant.String(), id)
	return id
}

// unchainedRow inserts a row as the chain's migration left rows written before it: no seq,
// in the named stream. method and user_id are supplied because the legacy phase selects on
// both.
func unchainedRow(e *chainEnv, tenant uuid.UUID, stream, method, user, path string, at time.Time) string {
	e.t.Helper()
	id := uuid.NewString()
	e.mustChange(tenant, `INSERT INTO audit_events (id, tenant_id, timestamp, method, path, status_code, user_id, ip_address, user_agent, duration_ms, stream)
		VALUES ($1, $2, `+tsLiteral(e.d.dialect, at)+`, $3, $4, 200, $5, '10.0.0.9', 'legacy-agent', 1, $6)`,
		id, tenant.String(), method, path, user, stream)
	return id
}

// cursorRaw decodes a cursor into its colon-separated form, so a test can assert which
// chain and phase it names rather than only that paging worked.
func cursorRaw(t *testing.T, cur string) string {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(cur)
	if err != nil {
		t.Fatalf("cursor %q is not base64: %v", cur, err)
	}
	return string(b)
}

// TestTheEventsStreamDefaultsPerFilter is TASK's test (c): the stream a read uses is chosen
// from the filters, and only a domain read sees domain rows.
func TestTheEventsStreamDefaultsPerFilter(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant, other := uuid.New(), uuid.New()
		run, user := uuid.NewString(), "user-"+uuid.NewString()[:8]

		// The other tenant's rows are the known-invisible set: no read below may return one.
		otherDomain := domainRunRow(e, p, other, run, "t1", "theirs")
		otherAccess := requestRow(e, p, other, user, "GET", "/api/x")

		d1 := domainRunRow(e, p, tenant, run, "t1", "user-a")
		d2 := domainRunRow(e, p, tenant, run, "t2", "user-b") // user_id != run: the two predicates must not cover for each other
		l1 := workflowRow(e, p, tenant, run, "t1")
		l2 := workflowRow(e, p, tenant, run, "t2")
		a1 := requestRow(e, p, tenant, user, "GET", "/api/x")
		a2 := requestRow(e, p, tenant, user, "POST", "/api/y")
		a3 := requestRow(e, p, tenant, user+"2", "GET", "/api/x")
		g1 := eventsAppend(e, p, chainEvent{tenantID: tenant, stream: streamDomain, userID: user, method: "GET", path: "/api/x", statusCode: 200})

		cases := []struct {
			label  string
			params url.Values
			want   []string
		}{
			{"run_id", url.Values{"run_id": {run}}, []string{d1, d2, l1, l2}},
			{"method=workflow:record_event", url.Values{"method": {workflowEventMethod}}, []string{d1, d2, l1, l2}},
			{"stream=domain", url.Values{"stream": {streamDomain}}, []string{d1, d2, g1, l1, l2}},
			{"stream=access", url.Values{"stream": {streamAccess}}, []string{a1, a2, a3, l1, l2}},
			{"path", url.Values{"path": {"/api/x"}}, []string{a1, a3}},
			{"user_id", url.Values{"user_id": {user}}, []string{a1, a2}},
			{"no filter", url.Values{}, []string{a1, a2, a3, l1, l2}},
		}
		banned := map[string]string{otherDomain: "the other tenant's domain row", otherAccess: "the other tenant's request row"}
		for _, c := range cases {
			got, _ := mustGet(e, p, tenant, "/audit/events?"+c.params.Encode())
			checkExactlyOnce(t, c.label, c.want, got)
			notIn(t, c.label, got, banned)
			// A run's trail is the workflow rows, not every domain row: g1 is a domain row
			// with the same user_id and must not ride along on a run_id or method read.
			if c.label == "run_id" || c.label == "method=workflow:record_event" {
				for _, ev := range got {
					if ev.ID == g1 {
						t.Errorf("%s: returned the domain GET row %s, which is not a workflow event of the run", c.label, g1)
					}
				}
			}
		}
	})
}

// TestTheEventsStreamContradictionIsRefused is TASK's test (d): asking for the access chain
// and for a filter that only the domain chain can answer is a 400, not an empty page.
func TestTheEventsStreamContradictionIsRefused(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		run := uuid.NewString()
		domainRunRow(e, p, tenant, run, "t1", "user-a")

		for _, c := range []struct {
			label  string
			params url.Values
			want   int
			body   string
		}{
			{"run_id and stream=access", url.Values{"run_id": {run}, "stream": {streamAccess}}, 400, "stream=access"},
			{"method and stream=access", url.Values{"method": {workflowEventMethod}, "stream": {streamAccess}}, 400, "stream=access"},
			{"run_id and stream=domain", url.Values{"run_id": {run}, "stream": {streamDomain}}, 200, ""},
			{"an unknown stream", url.Values{"stream": {"sideways"}}, 400, "access"},
		} {
			code, _, body, _ := getEvents(e, p, tenant, "/audit/events?"+c.params.Encode())
			if code != c.want {
				t.Errorf("%s: status %d, want %d (%s)", c.label, code, c.want, body)
			}
			if c.want == 400 && !strings.Contains(body, c.body) {
				t.Errorf("%s: the 400 does not name %q: %s", c.label, c.body, body)
			}
		}
	})
}

// TestTheEventsStreamResolver is the pure half of (d): the rule, with no database, so the
// contradiction arm is pinned even where the HTTP arm cannot run.
func TestTheEventsStreamResolver(t *testing.T) {
	for _, c := range []struct {
		label  string
		q      url.Values
		want   string
		wantOK bool
	}{
		{"no filter", url.Values{}, streamAccess, true},
		{"run_id", url.Values{"run_id": {"x"}}, streamDomain, true},
		{"method", url.Values{"method": {workflowEventMethod}}, streamDomain, true},
		{"stream=access", url.Values{"stream": {streamAccess}}, streamAccess, true},
		{"stream=domain", url.Values{"stream": {streamDomain}}, streamDomain, true},
		{"a legal explicit pair", url.Values{"stream": {streamDomain}, "run_id": {"x"}}, streamDomain, true},
		{"run_id and stream=access", url.Values{"run_id": {"x"}, "stream": {streamAccess}}, "", false},
		{"method and stream=access", url.Values{"method": {workflowEventMethod}, "stream": {streamAccess}}, "", false},
		{"an empty run_id still asks for domain", url.Values{"run_id": {""}, "stream": {streamAccess}}, "", false},
		{"an unknown stream", url.Values{"stream": {"sideways"}}, "", false},
	} {
		got, err := resolveEventsStream(c.q)
		if c.wantOK {
			if err != nil || got != c.want {
				t.Errorf("%s: got (%q, %v), want %q", c.label, got, err, c.want)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: got %q and no error, want a refusal", c.label, got)
		}
	}
}

// TestAnEventsCursorIsRefusedOnAnotherStream is TASK's test (e). It seeds one row in each
// of the four phases a domain read walks, plus a SECOND legacy unchained row: page 4 then
// returns want+1 rows and is truncated, which is what makes the fourth cursor form (`lu:`)
// exist at all. With one row per phase, page 4 ends with len(page) == limit, `more` stays
// false, and the `lu:` arm would silently never run.
func TestAnEventsCursorIsRefusedOnAnotherStream(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		run := uuid.NewString()
		now := time.Now().UTC().Truncate(time.Microsecond)

		domainRunRow(e, p, tenant, run, "t1", "user-a")                        // domain chained
		unchainedRow(e, tenant, streamDomain, "GET", run, "/d-unchained", now) // domain unchained
		// The non-legacy run_id predicate reads the run_id column, so the unchained domain
		// row needs one; run_id is outside the hash.
		e.mustChange(tenant, `UPDATE audit_events SET run_id = $1 WHERE tenant_id = $2 AND stream = 'domain' AND seq IS NULL`, run, tenant.String())
		workflowRow(e, p, tenant, run, "t1")                                        // legacy chained
		unchainedRow(e, tenant, streamAccess, workflowEventMethod, run, "/l1", now) // legacy unchained
		unchainedRow(e, tenant, streamAccess, workflowEventMethod, run, "/l2", now) // legacy unchained, the probe

		// Walk the domain read, one row per page, collecting every cursor it hands out.
		var cursors []string
		cur := ""
		for page := 0; page < 10; page++ {
			q := url.Values{"run_id": {run}, "limit": {"1"}}
			if cur != "" {
				q.Set("cursor", cur)
			}
			evs, next := mustGet(e, p, tenant, "/audit/events?"+q.Encode())
			if len(evs) != 1 {
				t.Fatalf("page %d returned %d rows, want 1", page+1, len(evs))
			}
			if next == "" {
				break
			}
			cursors = append(cursors, next)
			cur = next
		}
		// Paging must have produced all four forms. The `lu:` form is the one a fixture of
		// one row per phase cannot produce.
		forms := map[string]bool{}
		for _, c := range cursors {
			raw := cursorRaw(t, c)
			if i := strings.LastIndex(raw, ":"); i > 0 && strings.HasSuffix(raw, ":"+streamDomain) {
				forms[strings.SplitN(raw, ":", 2)[0]] = true
			}
		}
		for _, want := range []string{"c", "u", "lc", "lu"} {
			if !forms[want] {
				t.Errorf("paging a domain read never issued a %q cursor (issued: %v)", want, cursors)
			}
		}

		// Every cursor a domain read issued is refused by an access read.
		for _, c := range cursors {
			code, _, body, _ := getEvents(e, p, tenant, "/audit/events?stream=access&cursor="+url.QueryEscape(c))
			if code != 400 || !strings.Contains(body, "another stream") {
				t.Errorf("replaying a domain cursor %q on an access read: %d %s, want 400 naming another stream", c, code, body)
			}
			// And each works on its own stream.
			if code, _, body, _ := getEvents(e, p, tenant, "/audit/events?run_id="+url.QueryEscape(run)+"&stream=domain&limit=1&cursor="+url.QueryEscape(c)); code != 200 {
				t.Errorf("replaying %q on its own stream: %d %s, want 200", c, code, body)
			}
		}

		// A cursor issued on an access read is refused on a domain read.
		accessEvs, accessCur := mustGet(e, p, tenant, "/audit/events?stream=access&limit=1")
		if len(accessEvs) != 1 || accessCur == "" {
			t.Fatalf("an access read of limit 1 handed out %d rows and cursor %q", len(accessEvs), accessCur)
		}
		if code, _, body, _ := getEvents(e, p, tenant, "/audit/events?stream=domain&cursor="+url.QueryEscape(accessCur)); code != 400 || !strings.Contains(body, "another stream") {
			t.Errorf("an access cursor on a domain read: %d %s, want 400", code, body)
		}

		// An old-form cursor (no stream) is an access cursor: accepted on an access read,
		// refused on a read that now resolves to domain. This is decision 4, pinned.
		old := base64.RawURLEncoding.EncodeToString([]byte("c:1:" + tenant.String()))
		if code, _, body, _ := getEvents(e, p, tenant, "/audit/events?stream=access&cursor="+url.QueryEscape(old)); code != 200 {
			t.Errorf("an old-form cursor on an access read: %d %s, want 200", code, body)
		}
		if code, _, body, _ := getEvents(e, p, tenant, "/audit/events?stream=domain&cursor="+url.QueryEscape(old)); code != 400 || !strings.Contains(body, "another stream") {
			t.Errorf("an old-form cursor on a domain read: %d %s, want 400", code, body)
		}
	})
}

// TestAnEventsCursorRoundTripsEveryForm is the pure half of (e): every encoding parses back
// to the phase, stream and position it was built from, and the forms that cannot exist are
// malformed.
func TestAnEventsCursorRoundTripsEveryForm(t *testing.T) {
	tenant := uuid.New()
	id := uuid.NewString()
	micros := int64(1700000000000123)
	seq := int64(7)

	enc := func(stream string, legacy bool, s *int64, m int64, i string) string {
		return encodeEventsCursor(tenant, stream, legacy, s, m, i)
	}
	for _, c := range []struct {
		label  string
		cur    string
		phase  string
		legacy bool
		stream string
	}{
		{"new chained", enc(streamDomain, false, &seq, 0, ""), "c", false, streamDomain},
		{"new unchained", enc(streamDomain, false, nil, micros, id), "u", false, streamDomain},
		{"legacy chained", enc(streamDomain, true, &seq, 0, ""), "c", true, streamDomain},
		{"legacy unchained", enc(streamDomain, true, nil, micros, id), "u", true, streamDomain},
		{"new chained access", enc(streamAccess, false, &seq, 0, ""), "c", false, streamAccess},
		{"old chained", base64.RawURLEncoding.EncodeToString([]byte("c:7:" + tenant.String())), "c", false, streamAccess},
		{"old unchained", base64.RawURLEncoding.EncodeToString([]byte("u:1700000000000123:" + id + ":" + tenant.String())), "u", false, streamAccess},
	} {
		cur, err := parseEventsCursor(c.cur, tenant)
		if err != nil {
			t.Errorf("%s: %v", c.label, err)
			continue
		}
		if cur.phase != c.phase || cur.legacy != c.legacy || cur.stream != c.stream {
			t.Errorf("%s: parsed to phase %q legacy %v stream %q, want %q %v %q", c.label, cur.phase, cur.legacy, cur.stream, c.phase, c.legacy, c.stream)
		}
		if c.phase == "c" && cur.seq != seq {
			t.Errorf("%s: seq %d, want %d", c.label, cur.seq, seq)
		}
		if c.phase == "u" && (cur.micros != micros || cur.id != id) {
			t.Errorf("%s: (%d, %s), want (%d, %s)", c.label, cur.micros, cur.id, micros, id)
		}
	}

	for _, c := range []struct {
		label string
		cur   string
	}{
		{"a legacy cursor naming access", base64.RawURLEncoding.EncodeToString([]byte("lc:7:" + tenant.String() + ":access"))},
		{"a legacy cursor naming no known stream", base64.RawURLEncoding.EncodeToString([]byte("lu:1:" + id + ":" + tenant.String() + ":sideways"))},
		{"a new cursor naming no known stream", base64.RawURLEncoding.EncodeToString([]byte("c:7:" + tenant.String() + ":sideways"))},
		{"a two-part c cursor", base64.RawURLEncoding.EncodeToString([]byte("c:5"))},
	} {
		if _, err := parseEventsCursor(c.cur, tenant); err == nil {
			t.Errorf("%s: parsed without an error", c.label)
		}
	}
}

// TestARecordEventRunThatStraddlesTheSplitReadsWhole is TASK's test (e): a run whose
// workflow events were written by the OLD producer (access chain) and by record_event after
// S3 (domain chain) is returned whole by one paged run_id read. The post-split call's
// WorkflowID differs from its RunID so the legacy phase's user_id predicate cannot be what
// returns it: only the domain chain's run_id column can.
func TestARecordEventRunThatStraddlesTheSplitReadsWhole(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		run := uuid.NewString()
		const workflowID = "wf-straddles"

		pre := workflowRow(e, p, tenant, run, "pre-split")
		if _, err := p.recordEvent(recordEventCallCtxWithRun(tenant, workflowID, run, 0),
			RecordEventInput{EventType: "post-split"}); err != nil {
			t.Fatalf("recordEvent: %v", err)
		}
		post := recordEventStepID(tenant, workflowID, run, 0).String()

		var got []gotEvent
		cur := ""
		for page := 0; page < 10; page++ {
			q := url.Values{"run_id": {run}, "limit": {"1"}}
			if cur != "" {
				q.Set("cursor", cur)
			}
			evs, next := mustGet(e, p, tenant, "/audit/events?"+q.Encode())
			got = append(got, evs...)
			if next == "" {
				break
			}
			cur = next
		}
		if !checkExactlyOnce(t, "a record_event run across the split", []string{pre, post}, got) {
			return
		}
		// Chain order: the domain chain's rows are the first phases, the pre-split access
		// rows the legacy phases at the end.
		if ids := idsOf(got); len(ids) == 2 && (ids[0] != post || ids[1] != pre) {
			t.Errorf("the run's rows came back as %v, want [post-split, pre-split]", ids)
		}
	})
}

// TestARunThatStraddlesTheSplitReadsWhole is TASK's test (f): a run whose rows span the
// split is returned whole, paged by a cursor that names its chain and phase at each
// boundary.
func TestARunThatStraddlesTheSplitReadsWhole(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		run := uuid.NewString()
		now := time.Now().UTC().Truncate(time.Microsecond)

		preChained := workflowRow(e, p, tenant, run, "pre-chained")
		preUnchained := unchainedRow(e, tenant, streamAccess, workflowEventMethod, run, "pre-unchained", now)
		d1 := domainRunRow(e, p, tenant, run, "post-1", "someone-else")
		d2 := domainRunRow(e, p, tenant, run, "post-2", "someone-else-too")

		want := []string{preChained, preUnchained, d1, d2}
		var got []gotEvent
		var pageCursors []string
		cur := ""
		for page := 0; page < 10; page++ {
			q := url.Values{"run_id": {run}, "limit": {"1"}}
			if cur != "" {
				q.Set("cursor", cur)
			}
			evs, next := mustGet(e, p, tenant, "/audit/events?"+q.Encode())
			got = append(got, evs...)
			if next == "" {
				break
			}
			pageCursors = append(pageCursors, next)
			cur = next
		}
		checkExactlyOnce(t, "run across the split", want, got)

		// The first two pages are the two domain chained rows; their cursors must name the
		// domain chain and the chained phase, not the phase that was probed for the next page.
		if len(pageCursors) < 3 {
			t.Fatalf("paging produced %d cursors (%v), want at least 3", len(pageCursors), pageCursors)
		}
		if want := "c:2:" + tenant.String() + ":domain"; cursorRaw(t, pageCursors[0]) != want {
			t.Errorf("page 1's cursor is %q, want %q", cursorRaw(t, pageCursors[0]), want)
		}
		if want := "c:1:" + tenant.String() + ":domain"; cursorRaw(t, pageCursors[1]) != want {
			t.Errorf("page 2's cursor is %q, want %q (a queried-phase cursor would say lc:)", cursorRaw(t, pageCursors[1]), want)
		}
		if raw := cursorRaw(t, pageCursors[2]); !strings.HasPrefix(raw, "lc:") || !strings.HasSuffix(raw, ":domain") {
			t.Errorf("page 3's cursor is %q, want an lc: cursor for the legacy phase", raw)
		}
	})
}

// TestTheBreakAPlainReadNoLongerReturnsAPostSplitWorkflowEvent is TASK's test (g): the
// documented break, pinned. After S3 a read that does not select the domain stream stops
// returning workflow events written by record_event; a pre-split access row sits beside the
// post-split one so the absence cannot be explained by an empty table.
func TestTheBreakAPlainReadNoLongerReturnsAPostSplitWorkflowEvent(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		run := uuid.NewString()

		pre := workflowRow(e, p, tenant, run, "tenant.suspended")
		if _, err := p.recordEvent(recordEventCallCtx(tenant, run, 0),
			RecordEventInput{EventType: "tenant.suspended"}); err != nil {
			t.Fatalf("recordEvent: %v", err)
		}
		post := recordEventStepID(tenant, run, run, 0).String()

		// Reads that do not select the domain stream no longer return the post-split event.
		for _, c := range []struct {
			label  string
			params url.Values
		}{
			{"path", url.Values{"path": {"tenant.suspended"}}},
			{"user_id", url.Values{"user_id": {run}}},
			{"no filter", url.Values{}},
		} {
			got, _ := mustGet(e, p, tenant, "/audit/events?"+c.params.Encode())
			ids := idsOf(got)
			if !contains(ids, pre) {
				t.Errorf("%s: did not return the pre-split row %s (the table is not empty)", c.label, pre)
			}
			if contains(ids, post) {
				t.Errorf("%s: returned the post-split workflow event %s, which the break removes from a plain read", c.label, post)
			}
		}

		// The replacement: the same filter plus stream=domain. It also returns the pre-split
		// row, because a domain read ends with the access chain's legacy phases -- correct,
		// and S2 pins it. Assert the post-split row is present; do NOT assert the pre-split
		// row is absent.
		got, _ := mustGet(e, p, tenant, "/audit/events?path=tenant.suspended&stream=domain")
		if !contains(idsOf(got), post) {
			t.Errorf("stream=domain&path= did not return the post-split row %s", post)
		}

		// Filters that imply the domain stream are not broken by the split.
		for _, c := range []struct {
			label  string
			params url.Values
		}{
			{"run_id", url.Values{"run_id": {run}}},
			{"method", url.Values{"method": {workflowEventMethod}}},
		} {
			got, _ := mustGet(e, p, tenant, "/audit/events?"+c.params.Encode())
			if !contains(idsOf(got), post) {
				t.Errorf("%s: did not return the post-split row %s", c.label, post)
			}
		}
	})
}
