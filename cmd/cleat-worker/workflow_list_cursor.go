package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// These parameters control the listing order and page position.
//
//	order_by   created_at (the default) or state.<key> for a published sortable state key.
//	direction  desc (the default) or asc.
//	cursor     the X-Next-Cursor of the previous page.
const (
	paramOrderBy   = "order_by"
	paramDirection = "direction"
	paramCursor    = "cursor"

	// hdrNextCursor carries the cursor for the page after this one. It is sent when the request asked for an order or
	// brought a cursor, and the page is as long as limit; a page of exactly limit runs that is also the last one
	// yields a cursor whose page is empty, which is how a keyset says "no more" without counting.
	hdrNextCursor = "X-Next-Cursor"

	listCursorVersion = 1
)

// listOrderParams is what the request said about the order and the position.
type listOrderParams struct {
	StateKey  string
	RawCursor string
	Asc       bool
	After     *engine.WorkflowListPosition
	Wanted    bool // the request named an order, a direction or a cursor, so the response carries X-Next-Cursor
}

// listCursor is the wire form of a position. It is opaque to a caller (base64 of JSON, versioned) and it carries a
// hash of the query it was issued for, so a cursor handed to a different filter, direction or tenant is refused
// rather than read as a position in a list it was never a position in.
//
// The hash is a consistency check and NOT a credential. A caller can build a cursor for their own query by hand,
// and nothing is lost by that: a position names no row, only a place in the order, and the page after it is
// scoped to the caller's tenant as any listing is (the store names the tenant in the statement as well as relying
// on row-level security).
type listCursor struct {
	V  int    `json:"v"`
	T  string `json:"t"`  // created_at of the last run on the page, RFC 3339 with nanoseconds, UTC
	ID string `json:"id"` // its id
	H  string `json:"h"`  // listQueryHash of the query that issued it
}

var (
	errCursorMalformed = errors.New("cursor is not one this server issued: pass the X-Next-Cursor of the previous page unchanged")
	errCursorOtherList = errors.New("cursor was issued for a different listing (another filter, order, direction or tenant): start again without a cursor")
)

// listOrderParamsFromQuery reads and checks order_by, direction and cursor. tenant is the caller's, "" when the
// worker runs without authentication.
func listOrderParamsFromQuery(q url.Values, tenant string) (listOrderParams, error) {
	var p listOrderParams
	if v, ok := q[paramOrderBy]; ok {
		p.Wanted = true
		if len(v) != 1 {
			return p, engine.ErrListOrderUnsupported
		}
		if key, ok := strings.CutPrefix(v[0], "state."); ok && engine.ValidStateOrderKey(key) {
			p.StateKey = key
		} else if v[0] != "" && v[0] != engine.ListOrderCreatedAt {
			return p, engine.ErrListOrderUnsupported
		}
	}
	if v, ok := q[paramDirection]; ok {
		p.Wanted = true
		if len(v) != 1 || (v[0] != "asc" && v[0] != "desc") {
			return p, fmt.Errorf("direction is asc or desc (got %q)", strings.Join(v, ","))
		}
		p.Asc = v[0] == "asc"
	}
	if p.StateKey != "" {
		if q.Get("redact") == "true" {
			return p, errors.New("state order cannot be combined with redact=true")
		}
		if q.Has("offset") {
			offset, err := strconv.Atoi(q.Get("offset"))
			if err != nil || offset < 0 {
				return p, errors.New("offset must be a nonnegative integer")
			}
		}
	}

	raw := q.Get(paramCursor)
	if _, ok := q[paramCursor]; ok {
		p.Wanted = true
		if raw == "" {
			return p, errors.New("cursor is empty: omit it for the first page, or pass the X-Next-Cursor of the previous page")
		}
		if q.Get("offset") != "" || (p.StateKey != "" && q.Has("offset")) {
			return p, errors.New("a cursor and an offset cannot be combined: use one to page")
		}
		if p.StateKey != "" {
			p.RawCursor = raw
			return p, nil
		}
		c, err := decodeListCursor(raw)
		if err != nil {
			return p, err
		}
		if c.H != listQueryHash(q, tenant, p.Asc) {
			return p, errCursorOtherList
		}
		at, err := time.Parse(time.RFC3339Nano, c.T)
		if err != nil {
			return p, errCursorMalformed
		}
		p.After = &engine.WorkflowListPosition{CreatedAt: at, ID: c.ID}
	}
	return p, nil
}

// nextListCursor is the cursor for the page after one that ended at last.
func nextListCursor(q url.Values, tenant string, asc bool, last engine.WorkflowInstance) string {
	b, _ := json.Marshal(listCursor{
		V:  listCursorVersion,
		T:  last.CreatedAt.UTC().Format(time.RFC3339Nano),
		ID: last.ID,
		H:  listQueryHash(q, tenant, asc),
	})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeListCursor(s string) (listCursor, error) {
	var c listCursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.V != listCursorVersion || c.T == "" || c.ID == "" || c.H == "" {
		return listCursor{}, errCursorMalformed
	}
	return c, nil
}

// listQueryHash identifies WHICH listing a cursor is a position in: every parameter that selects or orders rows,
// the direction normalised, and the tenant. The parameters that only size or present a page (limit, offset,
// cursor, include, state_keys, redact) are left out, so a client can change the page size, or ask for state, between
// pages. A repeated parameter's values are sorted, because a set in a different order is the same set.
func listQueryHash(q url.Values, tenant string, asc bool) string {
	return listQueryHashForOrder(q, tenant, asc, engine.ListOrderCreatedAt)
}

func listQueryHashForOrder(q url.Values, tenant string, asc bool, order string) string {
	skip := map[string]bool{
		"limit": true, "offset": true, paramCursor: true, "include": true, "state_keys": true, "redact": true,
		paramOrderBy: true, paramDirection: true,
	}
	names := make([]string, 0, len(q))
	for name := range q {
		if !skip[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	h := sha256.New()
	fmt.Fprintf(h, "tenant=%q\norder=%s asc=%t\n", tenant, order, asc)
	for _, name := range names {
		vals := append([]string(nil), q[name]...)
		sort.Strings(vals)
		fmt.Fprintf(h, "%q=%q\n", name, vals)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}
