package kvstore

// get and list: the workflow-callable reads of cleat#4518 S2, plus this
// plugin's one copy of the tenant refusal (design row 9 of
// docs/design/workflow-callable-storage.md).
//
// Both are reads. They write nothing, add no migration and change no HTTP
// route; put, delete and the dedup table are S3, eventstore is S4, the SDK
// wrappers are S5.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

const (
	// maxEncodedResponseBytes is the owner's cap (design row 5, answered
	// 2026-12-04): the ENCODED response, measured after json.Marshal, for get
	// and for list. It is an INVARIANT: no response either function returns
	// may exceed it.
	maxEncodedResponseBytes = 32 * 1024

	// listPageByteBudget is this plan's page budget, chosen under the owner's
	// row-5b rule ("a byte budget on the encoded page BELOW the cap in row
	// 5"). The owner set the rule; 24 KiB is this plan's value for it. A stop
	// condition, not the invariant; the cap still applies to every page.
	listPageByteBudget = 24 * 1024

	listMaxItems = 100 // row 5b: at most 100 items, whichever comes first

	// maxKeyBytes is what THIS FUNCTION accepts (row 5c), not a property of
	// stored keys. The HTTP PUT path stores a key with no length check at all
	// (plugins/kvstore/routes.go, handlePut) and PostgreSQL's column is
	// `key TEXT`, unbounded (plugins/kvstore/migrations.go). A stored key may
	// therefore be arbitrarily long on PostgreSQL, which is why every bound
	// that concerns stored keys below is measured on the actual data.
	maxKeyBytes = 255
)

// RegisterHostFunctions registers the two workflow-callable reads. The plugin
// name is implicit ("kvstore"), as it is for every sibling plugin.
//
// Row 6: Idempotent true and SameValueOnReplay false, so a replay serves the
// recorded answer rather than a value the world may since have changed.
func (p *Plugin) RegisterHostFunctions(scope plugin.FuncRegistry) error {
	if scope == nil {
		return fmt.Errorf("kvstore: nil function registry")
	}
	if err := plugin.RegisterTyped(scope, plugin.FuncOptions{
		Name: "get", Idempotent: true, SameValueOnReplay: false,
	}, p.get); err != nil {
		return err
	}
	return plugin.RegisterTyped(scope, plugin.FuncOptions{
		Name: "list", Idempotent: true, SameValueOnReplay: false,
	}, p.list)
}

// requireTenant is this plugin's one copy of the tenant refusal (design row 9:
// one private helper per storage plugin, no new public plugin API). It runs
// BEFORE ANY STATEMENT on every dialect, so MySQL -- which has no row-level
// policy -- refuses identically to PostgreSQL.
//
// The wording is auditlog's (plugins/auditlog/host_functions.go: "no tenant
// context", and `tenant %q is not a UUID`). It runs before the p.db == nil
// check as well, which is a deliberate difference from auditlog: row 9
// requires the refusal before any statement on every dialect, and running it
// first makes it provable with no database at all -- no test can pass because
// a nil-db check, or PostgreSQL's policy, refused instead of this helper.
func (p *Plugin) requireTenant(ctx context.Context, fn string) (uuid.UUID, error) {
	cc := plugin.CallContextFromContext(ctx)
	if cc == nil || cc.TenantID == "" {
		return uuid.Nil, fmt.Errorf("kvstore: %s: no tenant context", fn)
	}
	tid, err := uuid.Parse(cc.TenantID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("kvstore: %s: tenant %q is not a UUID: %w", fn, cc.TenantID, err)
	}
	return tid, nil
}

// GetInput is what a workflow supplies to get.
type GetInput struct {
	Key string `json:"key"`
}

// GetOutput is get's answer. Every field is a RESPONSE FIELD, so a workflow
// branches on it instead of parsing a message (design row 4): a missing key is
// Found false, and a response too large to deliver is TooLarge true with Size.
type GetOutput struct {
	Found    bool            `json:"found"`
	Value    json.RawMessage `json:"value,omitempty"` // absent when not found, or when TooLarge
	Version  int             `json:"version,omitempty"`
	TooLarge bool            `json:"too_large,omitempty"`

	// Size is the VALUE's encoded length -- len(json.Marshal(value)) -- which
	// is not any dialect's stored length. On the TooLarge path it may exceed
	// the cap: the flag is authoritative and Size is the magnitude (design row
	// 5a). A truncated prefix is never returned.
	Size int `json:"size,omitempty"`
}

// ListInput is what a workflow supplies to list.
type ListInput struct {
	Prefix string `json:"prefix,omitempty"`

	// Limit is the requested page size; <= 0 or > 100 means 100 (row 5b). It
	// is deliberately outside the cursor's hash, so a caller may change page
	// size mid-listing.
	Limit int `json:"limit,omitempty"`

	// After is an opaque cursor: the previous page's "next", passed back
	// unchanged. It is a stored key in disguise (see encodeListCursor), so it
	// carries no length bound (design row 5c bounds a key a CALLER supplies,
	// not one already stored).
	After string `json:"after,omitempty"`
}

// ListEntry is one key in a page. It NEVER carries a value (design row 2): a
// page of values can reach 1000 MiB through the HTTP shape, and a workflow
// that wants a value calls get.
//
// Size has two meanings, and they are the two different things a caller can be
// asking about:
//   - a NORMAL entry: the encoded length of the entry's VALUE -- the same
//     quantity get reports in Size, so a caller can decide whether to spend a
//     call on it.
//   - a TOO_LARGE entry: the encoded length of the entry ITSELF as it would
//     have been emitted normally ({key, version, size}) -- row 5b's "its own
//     encoded size". That is not necessarily the quantity that crossed the
//     page budget: an entry's own length can be well under the budget while
//     the page WITH ITS CURSOR crossed it. The flag is authoritative either
//     way; Size is the magnitude.
type ListEntry struct {
	Key      string `json:"key,omitempty"` // omitted on a too_large entry too big to carry it
	Version  int    `json:"version,omitempty"`
	Size     int    `json:"size"`
	TooLarge bool   `json:"too_large,omitempty"`
}

// ListOutput is one page. Entries is [] when empty, never null.
type ListOutput struct {
	Entries []ListEntry `json:"entries"`
	Next    string      `json:"next,omitempty"`
}

// hostRow is one row of the list statement.
type hostRow struct {
	key     string
	version int
	value   json.RawMessage
}

// get reads one key's JSON value, its version and its encoded size.
//
// The key-length bound (row 5c) is checked BEFORE any statement, and it is a
// BYTE bound: len(in.Key) > 255 accepts exactly 255 bytes and refuses 256.
// Design section 4.3's boundary is a key of 63 four-byte code points plus
// three ASCII bytes -- 255 bytes in 66 runes -- which this accepts.
//
// The cap is decided on the ENCODED response (row 5a): the candidate is
// marshalled exactly as RegisterTyped will marshal it, and only then is
// too_large set. A value whose stored form is under the cap can still encode
// over it: json.Marshal HTML-escapes <, > and & in a json.RawMessage
// (INFERRED from encoding/json's documented behaviour until measured here).
func (p *Plugin) get(ctx context.Context, in GetInput) (GetOutput, error) {
	tid, err := p.requireTenant(ctx, "get")
	if err != nil {
		return GetOutput{}, err
	}
	if p.db == nil {
		return GetOutput{}, fmt.Errorf("kvstore: get: no database")
	}
	if in.Key == "" {
		return GetOutput{}, fmt.Errorf("kvstore: get: invalid_input: key is required")
	}
	if len(in.Key) > maxKeyBytes {
		return GetOutput{}, fmt.Errorf("kvstore: get: too_long: key is %d bytes (%d max)", len(in.Key), maxKeyBytes)
	}

	qk := plugin.QuoteIdent("key", p.dialect)
	// created_at and updated_at are deliberately not selected: a workflow does
	// not need them and they would cost bytes against the cap.
	stmt := `SELECT value, version FROM kv_store WHERE tenant_id = $1 AND ` + qk + ` = $2`

	var (
		value   plugin.JSONColumn
		version int
	)
	err = plugin.ScanRow(p.db.QueryRow(ctx, stmt, tid, in.Key), &value, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return GetOutput{Found: false}, nil
	}
	if err != nil {
		return GetOutput{}, fmt.Errorf("kvstore: get: reading key %q: %w", in.Key, err)
	}

	size, err := encodedJSONLen(value.Raw)
	if err != nil {
		return GetOutput{}, fmt.Errorf("kvstore: get: encoding key %q stored value: %w", in.Key, err)
	}

	cand := GetOutput{Found: true, Value: value.Raw, Version: version, Size: size}
	b, err := json.Marshal(cand)
	if err != nil {
		return GetOutput{}, fmt.Errorf("kvstore: get: encoding key %q response: %w", in.Key, err)
	}
	if len(b) > maxEncodedResponseBytes {
		// Row 5a: no value at all, never a truncated prefix.
		return GetOutput{Found: true, Version: version, TooLarge: true, Size: size}, nil
	}
	return cand, nil
}

// list returns one page of a prefix's keys, versions and sizes -- never values
// (design row 2).
//
// A page stops at listMaxItems entries or when adding the next entry would
// put the ENCODED page (with its real cursor) over listPageByteBudget,
// whichever comes first (row 5b). An entry that is itself too large to emit
// normally is not dropped: the page is cut so that it is the first entry of
// the next page, and if it cannot fit even as a first entry it is marked
// too_large (see firstEntryTooLarge).
//
// The prefix and the cursor's key are NOT length-bounded (design row 5c bounds
// a key a caller passes to get; neither of these is one). Bounding them would
// block listing exactly the long stored keys the HTTP PUT path can create.
func (p *Plugin) list(ctx context.Context, in ListInput) (ListOutput, error) {
	tid, err := p.requireTenant(ctx, "list")
	if err != nil {
		return ListOutput{}, err
	}
	if p.db == nil {
		return ListOutput{}, fmt.Errorf("kvstore: list: no database")
	}

	limit := in.Limit
	if limit <= 0 || limit > listMaxItems {
		limit = listMaxItems
	}

	hash := listHash(tid, in.Prefix)
	after, err := decodeListCursor(in.After, hash)
	if err != nil {
		return ListOutput{}, fmt.Errorf("kvstore: list: %w", err)
	}

	qk := plugin.QuoteIdent("key", p.dialect)
	// limit+1 rows prove that a next page exists. `key > ''` is true for every
	// non-empty key, so the first page needs no conditional SQL.
	stmt := `SELECT ` + qk + `, version, value FROM kv_store
WHERE tenant_id = $1 AND ` + qk + ` LIKE $2 ESCAPE '!' AND ` + qk + ` > $3
ORDER BY ` + qk + ` ASC ` + plugin.LimitClause("$4", p.dialect)

	rows, err := p.db.Query(ctx, stmt, tid, likePrefixPattern(in.Prefix, p.dialect), after, limit+1)
	if err != nil {
		return ListOutput{}, fmt.Errorf("kvstore: list: reading keys with prefix %q: %w", in.Prefix, err)
	}
	// A tenant-scoped Query holds its transaction until the rows end, so an
	// early break without this leaks one.
	defer rows.Close()

	entries := make([]ListEntry, 0, limit)
	var (
		pending *hostRow // the one-row lookahead
		nextKey string   // the key the NEXT page resumes strictly after
		hasMore bool
	)

	// readRow consumes pending first, then rows.Next()+Scan. A Scan failure is
	// an ERROR, not end of stream: database/sql reports Next failures through
	// rows.Err() and Scan failures through nothing at all.
	readRow := func() (hostRow, bool, error) {
		if pending != nil {
			r := *pending
			pending = nil
			return r, true, nil
		}
		if !rows.Next() {
			return hostRow{}, false, nil
		}
		var (
			r hostRow
			v plugin.JSONColumn // the same scanner get uses: string on SQL Server, []byte elsewhere
		)
		if err := rows.Scan(&r.key, &r.version, &v); err != nil {
			return hostRow{}, false, err
		}
		r.value = v.Raw
		return r, true, nil
	}
	peek := func() (bool, error) {
		if pending != nil {
			return true, nil
		}
		r, ok, err := readRow()
		if err != nil || !ok {
			return false, err
		}
		pending = &r
		return true, nil
	}

	for {
		r, ok, err := readRow()
		if err != nil {
			return ListOutput{}, fmt.Errorf("kvstore: list: reading keys with prefix %q: %w", in.Prefix, err)
		}
		if !ok {
			break // clean end of stream: hasMore stays false
		}
		if len(entries) == limit {
			// Item bound: r was read and is NOT included, so the next page
			// starts strictly after the last DELIVERED key and then delivers r.
			hasMore, nextKey = true, entries[len(entries)-1].Key
			break
		}

		size, err := encodedJSONLen(r.value)
		if err != nil {
			return ListOutput{}, fmt.Errorf("kvstore: list: encoding key %q stored value: %w", r.key, err)
		}
		cand := ListEntry{Key: r.key, Version: r.version, Size: size}
		more, err := peek()
		if err != nil {
			return ListOutput{}, fmt.Errorf("kvstore: list: reading keys with prefix %q: %w", in.Prefix, err)
		}

		// The page EXACTLY as it would be delivered if it ended with cand: the
		// real cursor (which embeds cand.Key) is in the measurement, so no
		// reserve constant stands in for it.
		entries = append(entries, cand)
		page := ListOutput{Entries: entries}
		if more {
			page.Next = encodeListCursor(hash, r.key)
		}
		b, err := json.Marshal(page)
		if err != nil {
			return ListOutput{}, fmt.Errorf("kvstore: list: encoding the page: %w", err)
		}

		if len(b) <= listPageByteBudget {
			continue
		}

		// Over the page budget.
		if len(entries) > 1 {
			// Stop BEFORE cand: cand is delivered first on the next page, so
			// the resume key is the last DELIVERED entry's and nothing is
			// skipped.
			entries = entries[:len(entries)-1]
			hasMore, nextKey = true, entries[len(entries)-1].Key
			break
		}

		// cand would be the page's FIRST entry.
		entry, moreAfter, err := firstEntryTooLarge(cand, more, hash)
		if err != nil {
			return ListOutput{}, err
		}
		entries = append(entries[:0], entry)
		hasMore, nextKey = moreAfter, r.key // r.key, NOT entry.Key: form 2 omits the key
		break
	}

	if err := rows.Err(); err != nil { // Next() errors only; Scan errors are above
		return ListOutput{}, fmt.Errorf("kvstore: list: reading keys with prefix %q: %w", in.Prefix, err)
	}
	out := ListOutput{Entries: entries}
	if hasMore {
		out.Next = encodeListCursor(hash, nextKey)
	}
	return out, nil
}

// firstEntryTooLarge decides how a page whose FIRST entry alone exceeds the
// page budget is delivered. It measures every candidate page WITH THE REAL
// CURSOR -- the one past cand.Key, which the caller will deliver -- so the page
// it measures and the page the caller receives carry the same cursor.
//
// Three forms, the first that fits maxEncodedResponseBytes:
//
//	1 {"key":...,"version":V,"size":E,"too_large":true}  the key fits beside the cursor
//	2 {"size":E,"too_large":true}                        the key is what made it undeliverable
//	3 an error naming the key's length                    even the keyless form breaches the cap
//
// E is the entry's OWN encoded length as it would have been emitted normally
// (row 5b's "its own encoded size"), not the value's length: a value never
// makes a list entry large, and reporting a tiny value length beside a flag
// saying the entry could not be delivered at all would be a magnitude about
// the wrong thing. E is used in the fits measurement AND in the returned
// entry, so the measured page stays exactly the delivered page.
//
// It returns the entry to emit and whether a next page exists; the CALLER
// knows the resume key (cand.Key) and must use it, because form 2's entry does
// not carry the key.
func firstEntryTooLarge(cand ListEntry, more bool, hash string) (ListEntry, bool, error) {
	normal, err := json.Marshal(ListEntry{Key: cand.Key, Version: cand.Version, Size: cand.Size})
	if err != nil {
		return ListEntry{}, false, fmt.Errorf("kvstore: list: encoding a too-large entry: %w", err)
	}
	ownSize := len(normal)

	next := ""
	if more {
		next = encodeListCursor(hash, cand.Key)
	}
	// fits returns the encoding error rather than folding it into false: a
	// marshal failure is not "too big", and reporting it as form 3 would name
	// the key's length as the cause of something it did not cause.
	fits := func(e ListEntry) (bool, error) {
		b, err := json.Marshal(ListOutput{Entries: []ListEntry{e}, Next: next})
		if err != nil {
			return false, err
		}
		return len(b) <= maxEncodedResponseBytes, nil
	}

	form1 := ListEntry{Key: cand.Key, Version: cand.Version, Size: ownSize, TooLarge: true}
	ok, err := fits(form1)
	if err != nil {
		return ListEntry{}, false, fmt.Errorf("kvstore: list: encoding a too-large entry: %w", err)
	}
	if ok {
		return form1, more, nil
	}
	form2 := ListEntry{Size: ownSize, TooLarge: true}
	ok, err = fits(form2)
	if err != nil {
		return ListEntry{}, false, fmt.Errorf("kvstore: list: encoding a too-large entry: %w", err)
	}
	if ok {
		return form2, more, nil
	}
	return ListEntry{}, false, fmt.Errorf(
		"kvstore: list: a stored key of %d bytes cannot be resumed past within the %d-byte response cap",
		len(cand.Key), maxEncodedResponseBytes)
}

// encodedJSONLen is the encoded length of a stored JSON value: the number of
// bytes json.Marshal produces for it, which is the quantity every bound here is
// stated on. It is not any dialect's stored length -- PostgreSQL's JSONB
// normalises, MySQL and SQL Server keep the text as sent -- so no LENGTH()
// shortcut is available and every row's value must be read.
func encodedJSONLen(raw json.RawMessage) (int, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return 0, err
	}
	return len(b), nil
}

// likePrefixPattern turns a literal prefix into a LIKE pattern that matches
// exactly the keys beginning with it, escaping the three wildcards that matter
// on every dialect and, on SQL Server only, the bracket that opens a T-SQL
// character class.
//
// T-SQL's ESCAPE is documented for %, _ and the escape character itself; the
// idiom for a literal [ there is the bracket class [[]]. PostgreSQL and MySQL
// treat [ literally, so they get no rule. The SQL Server arm's real behaviour
// is UNMEASURED until this PR's CI runs it; this tree has no precedent either
// way (plugins/notifications/webhook_list_cursor.go escapes only ! and _).
//
// A single left-to-right pass, so ! -> !! cannot then be re-escaped and [[]]'s
// own [ is not re-visited: strings.Replacer never rescans what it writes.
func likePrefixPattern(prefix string, d plugin.Dialect) string {
	if d == plugin.DialectMSSQL {
		return likeEscaperMSSQL.Replace(prefix) + "%"
	}
	return likeEscaperCommon.Replace(prefix) + "%"
}

var (
	likeEscaperCommon = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	likeEscaperMSSQL  = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_", "[", "[[]")
)

// listHash binds a cursor to one (tenant, prefix) listing. It is a consistency
// check, not a credential: the tenant is pinned by the query too.
func listHash(tenant uuid.UUID, prefix string) string {
	sum := sha256.Sum256([]byte("kvstore\x00list\x00" + tenant.String() + "\x00" + prefix))
	return hex.EncodeToString(sum[:])[:32]
}

// listCursor is the wire form of a cursor. The key travels INSIDE JSON, not in
// a `:`-joined form: a stored key may contain any byte including `:` and
// control characters, and JSON is the only encoding here that round-trips an
// arbitrary key. The "v" tag lets a future format change be refused as
// malformed rather than misparsed.
type listCursor struct {
	V string `json:"v"`
	H string `json:"h"`
	K string `json:"k"`
}

func encodeListCursor(hash, lastKey string) string {
	b, err := json.Marshal(listCursor{V: "k1", H: hash, K: lastKey})
	if err != nil {
		// Marshal of three strings cannot fail; if that ever changes, a panic
		// here is a programming error rather than a caller's.
		panic("kvstore: encoding a list cursor: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeListCursor returns the key a page resumes strictly after. An empty
// cursor is the first page and decodes to "".
func decodeListCursor(raw, wantHash string) (string, error) {
	if raw == "" {
		return "", nil
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", fmt.Errorf("invalid_input: cursor is not one this server issued: pass the \"next\" of the previous page unchanged")
	}
	var c listCursor
	if err := json.Unmarshal(b, &c); err != nil || c.V != "k1" {
		return "", fmt.Errorf("invalid_input: cursor is not one this server issued: pass the \"next\" of the previous page unchanged")
	}
	if c.H != wantHash {
		return "", fmt.Errorf("invalid_input: cursor was issued for a different tenant or prefix: start again without a cursor")
	}
	return c.K, nil
}
