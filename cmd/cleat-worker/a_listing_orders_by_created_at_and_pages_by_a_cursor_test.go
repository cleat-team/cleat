package main

// cleat#4541, part (b). GET /api/workflows takes order_by (created_at only), direction (asc|desc) and cursor, and
// answers a full page with X-Next-Cursor. Ordering by a published state key is refused by name: it scans on every
// database and is wrong for long values on two of them (cleat#4647).
//
// The mock store returns the same rows whatever it is asked, so what these show is what the handler hands the store,
// what it refuses before the store is asked, and what cursor it issues and accepts back.

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

func pageOf(n int, from time.Time) []engine.WorkflowInstance {
	rows := make([]engine.WorkflowInstance, n)
	for i := range rows {
		rows[i] = engine.WorkflowInstance{ID: "wf-" + string(rune('a'+i)), CreatedAt: from.Add(-time.Duration(i) * time.Minute)}
	}
	return rows
}

func TestOrderAndDirectionReachTheStore(t *testing.T) {
	for _, c := range []struct {
		name    string
		url     string
		wantAsc bool
	}{
		{"nothing named is newest first", "/api/workflows", false},
		{"order_by=created_at alone is newest first", "/api/workflows?order_by=created_at", false},
		{"direction=desc is newest first", "/api/workflows?direction=desc", false},
		{"direction=asc is oldest first", "/api/workflows?direction=asc", true},
		{"order_by and direction together", "/api/workflows?order_by=created_at&direction=asc", true},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			sp := newListSpy(nil, 0)
			resp := get(t, sp, c.url)
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d (%s), want 200", resp.StatusCode, body)
			}
			if sp.got.OrderAsc != c.wantAsc || sp.got.OrderBy != engine.ListOrderCreatedAt || sp.got.After != nil {
				t.Errorf("the store was handed OrderBy=%q OrderAsc=%v After=%v, want created_at, %v, nil",
					sp.got.OrderBy, sp.got.OrderAsc, sp.got.After, c.wantAsc)
			}
		})
	}
}

func TestAnOrderTheListingCannotHonourIsRefusedBeforeTheStoreIsAsked(t *testing.T) {
	first := get(t, newListSpy(pageOf(2, time.Now()), 2), "/api/workflows?order_by=created_at&limit=2")
	cursor := first.Header.Get(hdrNextCursor)
	if cursor == "" {
		t.Fatal("UNMEASURED: a full page with order_by=created_at carried no X-Next-Cursor to reuse")
	}
	for _, c := range []struct {
		name, url, mention string
	}{
		{"a published state key", "/api/workflows?order_by=state.status", "order_by supports only created_at"},
		{"a state key says why", "/api/workflows?order_by=state.status", "ordering by a published state key is not supported"},
		{"a column of the table", "/api/workflows?order_by=id", "order_by supports only created_at"},
		{"order_by given twice", "/api/workflows?order_by=created_at&order_by=created_at", "order_by supports only created_at"},
		{"a direction that is neither", "/api/workflows?direction=sideways", "direction is asc or desc"},
		{"direction given twice", "/api/workflows?direction=asc&direction=desc", "direction is asc or desc"},
		{"an empty cursor", "/api/workflows?cursor=", "cursor is empty"},
		{"a cursor that is not one this server issued", "/api/workflows?cursor=not-a-cursor", "not one this server issued"},
		{"a cursor with an offset", "/api/workflows?limit=2&offset=2&cursor=" + url.QueryEscape(cursor), "cannot be combined"},
		{"a cursor with an offset of zero", "/api/workflows?limit=2&offset=0&cursor=" + url.QueryEscape(cursor), "cannot be combined"},
		{"a cursor under another filter", "/api/workflows?limit=2&def_name=other&cursor=" + url.QueryEscape(cursor), "different listing"},
		{"a cursor under another direction", "/api/workflows?limit=2&direction=asc&cursor=" + url.QueryEscape(cursor), "different listing"},
		{"a cursor under another state filter", "/api/workflows?limit=2&state.k=v&cursor=" + url.QueryEscape(cursor), "different listing"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			sp := newListSpy(pageOf(1, time.Now()), 1)
			asked := false
			sp.store.listWorkflowsFn = func(context.Context, engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
				asked = true
				return nil, nil
			}
			resp := get(t, sp, c.url)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", resp.StatusCode)
			}
			if msg := errBody(t, resp); !strings.Contains(msg, c.mention) {
				t.Errorf("error = %q, want it to mention %q", msg, c.mention)
			}
			if asked {
				t.Error("the store was asked: the refusal came after the query, so a refused listing ran anyway")
			}
		})
	}
}

func TestAFullPageCarriesTheCursorForTheNextAndAShortPageDoesNot(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 123456000, time.UTC)
	rows := pageOf(3, now)

	t.Run("a full page of an ordered listing", func(t *testing.T) {
		resp := get(t, newListSpy(rows, 9), "/api/workflows?order_by=created_at&limit=3")
		if resp.Header.Get(hdrNextCursor) == "" {
			t.Fatal("no X-Next-Cursor on a page as long as limit")
		}
	})

	t.Run("the cursor is the position of the last run, and comes back as the store's After", func(t *testing.T) {
		resp := get(t, newListSpy(rows, 9), "/api/workflows?direction=asc&limit=3&def_name=d")
		cursor := resp.Header.Get(hdrNextCursor)
		sp := newListSpy(nil, 0)
		// A different limit and the presentation parameters may change between pages; the listing may not.
		next := get(t, sp, "/api/workflows?direction=asc&def_name=d&limit=50&include=state&cursor="+url.QueryEscape(cursor))
		if next.StatusCode != http.StatusOK {
			t.Fatalf("the cursor it issued was refused: %d %s", next.StatusCode, errBody(t, next))
		}
		last := rows[len(rows)-1]
		if sp.got.After == nil || sp.got.After.ID != last.ID || !sp.got.After.CreatedAt.Equal(last.CreatedAt) {
			t.Errorf("the store was handed After=%+v, want the last run's position (%s, %s) to the nanosecond", sp.got.After, last.CreatedAt, last.ID)
		}
		if !sp.got.OrderAsc || sp.got.Offset != 0 {
			t.Errorf("the store was handed OrderAsc=%v Offset=%d: a page after a cursor is in the cursor's direction, with no offset", sp.got.OrderAsc, sp.got.Offset)
		}
	})

	t.Run("a page shorter than limit is the last, and says so by carrying none", func(t *testing.T) {
		resp := get(t, newListSpy(rows[:2], 2), "/api/workflows?order_by=created_at&limit=3")
		if h := resp.Header.Get(hdrNextCursor); h != "" {
			t.Errorf("X-Next-Cursor = %q on a short page", h)
		}
	})

	t.Run("an empty page carries none", func(t *testing.T) {
		resp := get(t, newListSpy(nil, 0), "/api/workflows?order_by=created_at&limit=3")
		if h := resp.Header.Get(hdrNextCursor); h != "" {
			t.Errorf("X-Next-Cursor = %q on an empty page", h)
		}
	})

	t.Run("a listing that asked for no order, direction or cursor is unchanged: no header", func(t *testing.T) {
		resp := get(t, newListSpy(rows, 9), "/api/workflows?limit=3")
		if h := resp.Header.Get(hdrNextCursor); h != "" {
			t.Errorf("X-Next-Cursor = %q on a listing that asked for nothing new", h)
		}
	})
}

// The hash a cursor carries is what stops a position being read in a list it was not a position in. The tenant is in
// it, so a cursor issued to one tenant is refused to another.
func TestACursorBelongsToTheTenantThatWasIssuedIt(t *testing.T) {
	q := url.Values{"def_name": {"d"}, "limit": {"10"}}
	last := engine.WorkflowInstance{ID: "wf-z", CreatedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	cursor := nextListCursor(q, "tenant-a", false, last)

	qc := url.Values{"def_name": {"d"}, "cursor": {cursor}}
	if _, err := listOrderParamsFromQuery(qc, "tenant-a"); err != nil {
		t.Fatalf("control: the issuing tenant's own cursor was refused: %v", err)
	}
	if _, err := listOrderParamsFromQuery(qc, "tenant-b"); err == nil || !strings.Contains(err.Error(), "different listing") {
		t.Errorf("another tenant's cursor: err = %v, want the different-listing refusal", err)
	}
	// And a state set given in another order is the same listing.
	a := url.Values{"state_in.k": {"x", "y"}}
	b := url.Values{"state_in.k": {"y", "x"}}
	if listQueryHash(a, "t", false) != listQueryHash(b, "t", false) {
		t.Error("a set given in a different order was read as a different listing")
	}
}

// A sealed deployment answers a state filter in a window of recent runs, newest first, paged by offset. An order or a
// position it cannot honour is a 422 that says so, never a page in the wrong order.
func TestASealedWindowSearchRefusesAnOrderItCannotHonour(t *testing.T) {
	ws := newWindowStore(true, nil, engine.ErrQueryStateWindowOrder)
	resp := serveList(t, ws, 1000, "/api/workflows?state.k=v&direction=asc")
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", resp.StatusCode)
	}
	if msg := errBody(t, resp); !strings.Contains(msg, "newest first") {
		t.Errorf("error = %q, want it to say the window search answers newest first", msg)
	}
	if !ws.gotFilter.OrderAsc {
		t.Error("the window search was not handed the direction it is meant to refuse")
	}
}
