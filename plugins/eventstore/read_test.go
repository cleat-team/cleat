package eventstore

// read: the page bounds (rows 5a/5b/5c), the tenant bound (row 10), and the
// refusals that must run before any statement.

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// TestAReadPageStopsOnTheEncodedSize pins row 5b's byte budget: with ten ~4 KiB
// events and a 24 KiB page budget, the page stops on SIZE well before the item
// bound, and the next page continues with no gap and no repeat.
//
// The mutant is "stop on item count only": all ten events come back on page
// one, and len(pageOne.Events) < 10 goes red.
func TestAReadPageStopsOnTheEncodedSize(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "page-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			// Each event is a JSON string of 4000 'a's: ~4 KiB eagerly, and no
			// HTML-escapable characters, so the stored and encoded sizes agree.
			pad := strings.Repeat("a", 4000)
			for i := int64(1); i <= 10; i++ {
				seedESEvent(t, p, tid, streamID, i, `{"n":`+strconv.FormatInt(i, 10)+`,"pad":"`+pad+`"}`)
			}

			ctx := dedupCtx(tid, "wf-page", "run-page", 1)
			pageOne, err := p.read(ctx, ReadInput{StreamID: streamID})
			if err != nil {
				t.Fatalf("first page: %v", err)
			}
			if len(pageOne.Events) >= 10 {
				t.Fatalf("the first page returned all %d events; the 24 KiB budget did not stop it", len(pageOne.Events))
			}
			if len(pageOne.Events) == 0 {
				t.Fatalf("the first page returned no events")
			}
			if pageOne.Next == 0 {
				t.Fatalf("the first page stopped with no next cursor")
			}
			// The page must fit the BUDGET, not merely the item bound: the
			// 32 KiB invariant truncation alone would also keep the item count
			// under ten, so this is the assertion that separates a byte stop
			// from an item stop.
			enc, err := json.Marshal(pageOne)
			if err != nil {
				t.Fatalf("encoding the first page: %v", err)
			}
			if len(enc) > readPageByteBudget {
				t.Fatalf("the first page encodes %d bytes, over the %d-byte budget", len(enc), readPageByteBudget)
			}

			// Walk the rest and assert the union is exactly 1..10, once each.
			seen := map[int64]int{}
			for _, e := range pageOne.Events {
				seen[e.Sequence]++
			}
			next := pageOne.Next
			for pages := 0; next != 0; pages++ {
				if pages > 20 {
					t.Fatalf("paging did not terminate; next=%d after %d pages", next, pages)
				}
				page, err := p.read(ctx, ReadInput{StreamID: streamID, FromSequence: next})
				if err != nil {
					t.Fatalf("page from %d: %v", next, err)
				}
				for _, e := range page.Events {
					seen[e.Sequence]++
				}
				next = page.Next
			}
			for i := int64(1); i <= 10; i++ {
				if seen[i] != 1 {
					t.Errorf("sequence %d was delivered %d times, want exactly 1", i, seen[i])
				}
			}
		})
	}
}

// TestAReadPageStopsAtTheItemBound pins row 5b's ITEM bound, which the byte
// test cannot: 150 tiny events (a few KB in total, far under any budget) with
// Limit 100 must return exactly 100 and a next cursor, and walking the stream
// with the same limit must deliver every sequence exactly once.
//
// The mutant is to delete the `len(entries) == limit` break: the one-row
// lookahead is then appended too, the page returns 101 entries and reports
// next = 0, so both the count and the walk go red.
func TestAReadPageStopsAtTheItemBound(t *testing.T) {
	const total = 150
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "item-bound-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			for i := int64(1); i <= total; i++ {
				seedESEvent(t, p, tid, streamID, i, `{"n":`+strconv.FormatInt(i, 10)+`}`)
			}

			ctx := dedupCtx(tid, "wf-item", "run-item", 1)
			page, err := p.read(ctx, ReadInput{StreamID: streamID, Limit: 100})
			if err != nil {
				t.Fatalf("first page: %v", err)
			}
			if len(page.Events) != 100 {
				t.Fatalf("the first page returned %d events, want exactly 100 (row 5b's item bound)", len(page.Events))
			}
			if page.Next == 0 {
				t.Fatalf("the first page stopped at the item bound with no next cursor")
			}
			// The events are tiny: this page is far under the byte budget, so
			// the stop above was the item bound and not a byte stop.
			if enc, err := json.Marshal(page); err != nil {
				t.Fatalf("encoding the first page: %v", err)
			} else if len(enc) > readPageByteBudget {
				t.Fatalf("the item-bound page encodes %d bytes, over the %d-byte budget; this test would not isolate the item bound", len(enc), readPageByteBudget)
			}

			seen := map[int64]int{}
			for _, e := range page.Events {
				seen[e.Sequence]++
			}
			next := page.Next
			for pages := 0; next != 0; pages++ {
				if pages > 5 {
					t.Fatalf("paging did not terminate; next=%d after %d pages", next, pages)
				}
				pg, err := p.read(ctx, ReadInput{StreamID: streamID, FromSequence: next, Limit: 100})
				if err != nil {
					t.Fatalf("page from %d: %v", next, err)
				}
				for _, e := range pg.Events {
					seen[e.Sequence]++
				}
				next = pg.Next
			}
			for i := int64(1); i <= total; i++ {
				if seen[i] != 1 {
					t.Errorf("sequence %d was delivered %d times, want exactly 1", i, seen[i])
				}
			}
		})
	}
}

// TestAReadHonoursTheMaxBytesBudget pins the caller-supplied budget: with a
// 3000-byte budget and twelve ~1 KiB events, the page stops well before the
// default 24 KiB budget would, fits the requested budget, and continues with a
// cursor that loses nothing.
//
// The mutant is to ignore in.MaxBytes (budget := readPageByteBudget): the page
// then carries all twelve events and the "< 12" assertion goes red. It also
// asserts the encoded page against the REQUESTED budget, which is what a
// returned page must honour.
func TestAReadHonoursTheMaxBytesBudget(t *testing.T) {
	const total = 12
	const maxBytes = 3000
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup)
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "maxbytes-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			pad := strings.Repeat("a", 1000)
			for i := int64(1); i <= total; i++ {
				seedESEvent(t, p, tid, streamID, i, `{"n":`+strconv.FormatInt(i, 10)+`,"pad":"`+pad+`"}`)
			}

			ctx := dedupCtx(tid, "wf-maxbytes", "run-maxbytes", 1)
			page, err := p.read(ctx, ReadInput{StreamID: streamID, MaxBytes: maxBytes})
			if err != nil {
				t.Fatalf("first page: %v", err)
			}
			if len(page.Events) >= total {
				t.Fatalf("the %d-byte budget returned all %d events; it was ignored", maxBytes, len(page.Events))
			}
			if len(page.Events) == 0 {
				t.Fatalf("the %d-byte budget returned no events (one ~1 KiB event fits)", maxBytes)
			}
			enc, err := json.Marshal(page)
			if err != nil {
				t.Fatalf("encoding the first page: %v", err)
			}
			if len(enc) > maxBytes {
				t.Fatalf("the page encodes %d bytes, over the requested %d-byte budget", len(enc), maxBytes)
			}
			if page.Next == 0 {
				t.Fatalf("the page stopped on the byte budget with no next cursor")
			}

			seen := map[int64]int{}
			for _, e := range page.Events {
				seen[e.Sequence]++
			}
			next := page.Next
			for pages := 0; next != 0; pages++ {
				if pages > 20 {
					t.Fatalf("paging did not terminate; next=%d after %d pages", next, pages)
				}
				pg, err := p.read(ctx, ReadInput{StreamID: streamID, FromSequence: next, MaxBytes: maxBytes})
				if err != nil {
					t.Fatalf("page from %d: %v", next, err)
				}
				for _, e := range pg.Events {
					seen[e.Sequence]++
				}
				next = pg.Next
			}
			for i := int64(1); i <= total; i++ {
				if seen[i] != 1 {
					t.Errorf("sequence %d was delivered %d times, want exactly 1", i, seen[i])
				}
			}
		})
	}
}

// TestAReadClampsTheByteBudgetToTheResponseCap pins the clamp at
// host_functions.go: `max_bytes` above the 32 KiB response cap is reduced to
// the cap, so the page never encodes more than maxEncodedResponseBytes.
//
// It matters that this is the CLAMP and not the truncation tail: the tail
// removes at most ONE entry and never re-checks, so if the clamp were removed
// a budget of 1 MiB over twenty ~4 KiB events would return a page of ~76 KiB,
// still over the cap. The mutant is to delete
// `if budget > maxEncodedResponseBytes { budget = maxEncodedResponseBytes }`,
// and this test's encoded-size assertion is what goes red.
func TestAReadClampsTheByteBudgetToTheResponseCap(t *testing.T) {
	const total = 20
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup)
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "clamp-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			pad := strings.Repeat("a", 4000)
			for i := int64(1); i <= total; i++ {
				seedESEvent(t, p, tid, streamID, i, `{"n":`+strconv.FormatInt(i, 10)+`,"pad":"`+pad+`"}`)
			}

			ctx := dedupCtx(tid, "wf-clamp", "run-clamp", 1)
			page, err := p.read(ctx, ReadInput{StreamID: streamID, MaxBytes: 1 << 20})
			if err != nil {
				t.Fatalf("first page with an over-cap MaxBytes: %v", err)
			}
			enc, err := json.Marshal(page)
			if err != nil {
				t.Fatalf("encoding the first page: %v", err)
			}
			if len(enc) > maxEncodedResponseBytes {
				t.Fatalf("the page encodes %d bytes, over the %d-byte response cap; max_bytes was not clamped",
					len(enc), maxEncodedResponseBytes)
			}
			if len(page.Events) >= total {
				t.Fatalf("the page returned all %d events; the cap did not bound it", len(page.Events))
			}
			if page.Next == 0 {
				t.Fatalf("the capped page stopped with no next cursor")
			}
		})
	}
}

// TestAReadReturnsTooLargeForOneEventOverTheBudget pins row 5a: an event whose
// own encoded size cannot fit the page budget comes back as a TooLarge entry
// carrying its size and NO body, and the following event is reachable via next.
//
// The fixture MUST be raw JSON text carrying '<' characters, not json.Marshal of
// a Go string: encoding/json escapes each '<' to < on the way out, which is
// what makes the encoded size far larger than the stored text. Marshalling the
// fixture first would escape before storage and the test would measure nothing.
func TestAReadReturnsTooLargeForOneEventOverTheBudget(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "toobig-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			big := `"` + strings.Repeat("<", 20000) + `"`
			seedESEvent(t, p, tid, streamID, 1, big)
			seedESEvent(t, p, tid, streamID, 2, `{"n":2}`)

			ctx := dedupCtx(tid, "wf-big", "run-big", 1)
			page, err := p.read(ctx, ReadInput{StreamID: streamID})
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if len(page.Events) != 1 {
				t.Fatalf("got %d entries, want 1 (the too-large entry)", len(page.Events))
			}
			e := page.Events[0]
			if !e.TooLarge {
				t.Fatalf("entry %d is not too_large; its body would breach the cap", e.Sequence)
			}
			if e.Event != nil {
				t.Errorf("a too_large entry carried a body of %d bytes; a truncated body must never be returned", len(e.Event))
			}
			if e.Size <= maxEncodedResponseBytes {
				t.Errorf("too_large entry Size = %d, want > the %d-byte cap (it is the encoded size)", e.Size, maxEncodedResponseBytes)
			}
			if page.Next != 1 {
				t.Errorf("next = %d, want 1 (the too-large event's own sequence, so the follower is reachable)", page.Next)
			}

			// The following small event is the first of the next page.
			page2, err := p.read(ctx, ReadInput{StreamID: streamID, FromSequence: page.Next})
			if err != nil {
				t.Fatalf("second page: %v", err)
			}
			if len(page2.Events) != 1 || page2.Events[0].Sequence != 2 || page2.Events[0].TooLarge {
				t.Fatalf("the event after a too-large one was not delivered: %+v", page2.Events)
			}
			if page2.Next != 0 {
				t.Errorf("the last page's next = %d, want 0", page2.Next)
			}
		})
	}
}

// TestAReadDoesNotCrossTenants pins row 10 for read.
//
// Tenants A and B SHARE one stream_id, and B's row is seeded FIRST. That
// ordering and the shared id are load-bearing: queryStreamPage filters on
// tenant_id AND stream_id, and the tenant predicate only decides anything when
// another tenant's row satisfies the other predicates. With different stream
// ids the mutant that drops tenant_id would still return one row and stay
// green; with B seeded second, a USING clause over the first row would still
// exclude it on some plans. Seeding the row the policy must EXCLUDE, first, is
// the known-positive the read-side needs (a policy over zero admitted rows is
// never evaluated).
func TestAReadDoesNotCrossTenants(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tidA, tidB := uuid.New(), uuid.New()
			streamID := "shared-" + uuid.NewString()
			t.Cleanup(func() {
				cleanupESTenant(t, p, tidA)
				cleanupESTenant(t, p, tidB)
			})

			seedESEvent(t, p, tidB, streamID, 1, `{"who":"B"}`)
			seedESEvent(t, p, tidA, streamID, 1, `{"who":"A"}`)

			page, err := p.read(dedupCtx(tidA, "wf", "run", 1), ReadInput{StreamID: streamID})
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if len(page.Events) != 1 {
				t.Fatalf("tenant A read %d events of a shared stream id, want only its own 1", len(page.Events))
			}
			var body struct {
				Who string `json:"who"`
			}
			if err := json.Unmarshal(page.Events[0].Event, &body); err != nil {
				t.Fatalf("decoding the event: %v", err)
			}
			if body.Who != "A" {
				t.Fatalf("tenant A read tenant B's event (%q)", body.Who)
			}
		})
	}
}

// TestAReadRefusesBeforeAnyStatement pins the statement-free refusals of row
// 5c and the tenant rule, on a fake whose read always fails: the refusal
// PREFIX is the evidence no statement ran, because a check that ran after the
// query would surface the fake's own error instead.
func TestAReadRefusesBeforeAnyStatement(t *testing.T) {
	store := newFakeEventStore()
	rawDB := sql.OpenDB(&fakeConnector{store: store})
	t.Cleanup(func() { _ = rawDB.Close() })
	p := &Plugin{
		db:      &engine.SQLDBAdapter{DB: rawDB, Dialect: plugin.DialectPostgres},
		dialect: plugin.DialectPostgres,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		config:  Config{MaxEventSize: 1 << 20},
	}

	// hostCtx, NOT dedupCtx: a tenant-marked context would send the statement
	// through engine.beginTenantTx, which issues its own set_config and would
	// fail on this fake before the plugin's query is reached.
	tid := uuid.New()
	hostCtx := func() context.Context {
		return plugin.WithCallContext(context.Background(), &plugin.CallContext{TenantID: tid.String()})
	}

	cases := []struct {
		name string
		ctx  context.Context
		in   ReadInput
		want string
	}{
		{"no call context at all", context.Background(), ReadInput{StreamID: "s"}, "eventstore: read: no tenant context"},
		{"empty tenant", plugin.WithCallContext(context.Background(), &plugin.CallContext{}), ReadInput{StreamID: "s"}, "eventstore: read: no tenant context"},
		{"a tenant that is not a UUID", plugin.WithCallContext(context.Background(), &plugin.CallContext{TenantID: "not-a-uuid"}), ReadInput{StreamID: "s"}, "is not a UUID"},
		{"an empty stream id", hostCtx(), ReadInput{}, "eventstore: read: invalid_input: stream_id is required"},
		{"a 256-byte stream id", hostCtx(), ReadInput{StreamID: strings.Repeat("s", 256)}, "eventstore: read: too_long: stream_id is 256 bytes (255 max)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := p.read(tc.ctx, tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}

	// The other side of the boundary: a 255-byte id is ACCEPTED by the length
	// check and reaches the query, where this fake refuses. That refusal, not a
	// too_long: prefix, is what proves the check admitted it.
	store.failOnRead = true
	_, err := p.read(hostCtx(), ReadInput{StreamID: strings.Repeat("s", 255)})
	if err == nil || !strings.Contains(err.Error(), "simulated read failure") {
		t.Fatalf("error = %v, want the fake driver's read refusal (a 255-byte id must pass the length check)", err)
	}
	if strings.Contains(err.Error(), "too_long") {
		t.Fatalf("error = %v, want no length refusal for 255 bytes", err)
	}
}
