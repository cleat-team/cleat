package kvstore

// get, list, put and delete: the workflow-callable reads and writes of
// cleat#4518, plus this plugin's one copy of the tenant refusal (design row 9
// of docs/design/workflow-callable-storage.md).
//
// put and delete write through ONE transaction that also carries the dedup
// token (migration Version 4, queries.go). A re-execution of the same step
// collides on the token and replays the recorded answer instead of writing
// twice. The HTTP routes in routes.go are unchanged and do not use the token.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"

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

// RegisterHostFunctions registers the workflow-callable reads and writes. The
// plugin name is implicit ("kvstore"), as it is for every sibling plugin.
//
// get and list carry row 6: Idempotent true and SameValueOnReplay false, so a
// replay serves the recorded answer rather than a value the world may since
// have changed.
//
// put and delete are NOT Idempotent (design 5.2): a second run of a put bumps
// the version twice and a second delete of the same key answers deleted:false
// for a key the first removed, so re-running them is a real second effect. What
// makes a re-execution safe is the dedup token, not the declaration.
func (p *Plugin) RegisterHostFunctions(scope plugin.FuncRegistry) error {
	if scope == nil {
		return fmt.Errorf("kvstore: nil function registry")
	}
	if err := plugin.RegisterTyped(scope, plugin.FuncOptions{
		Name: "get", Idempotent: true, SameValueOnReplay: false,
	}, p.get); err != nil {
		return err
	}
	if err := plugin.RegisterTyped(scope, plugin.FuncOptions{
		Name: "list", Idempotent: true, SameValueOnReplay: false,
	}, p.list); err != nil {
		return err
	}
	if err := plugin.RegisterTyped(scope, plugin.FuncOptions{
		Name: "put", Idempotent: false, SameValueOnReplay: false,
	}, p.put); err != nil {
		return err
	}
	return plugin.RegisterTyped(scope, plugin.FuncOptions{
		Name: "delete", Idempotent: false, SameValueOnReplay: false,
	}, p.delete)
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

// ---------------------------------------------------------------------------
// The dedup token (design 5.4, rows 7a/7c)
// ---------------------------------------------------------------------------

const (
	// maxEncodedWriteRequestBytes is the owner's cap (design row 5, answered
	// 2026-12-04): a put's REQUEST, measured after json.Marshal of the decoded
	// input. 32 KiB, the same owner value as maxEncodedResponseBytes.
	//
	// It is measured on the re-encoded request, not on the guest's wire bytes,
	// and the two are NOT the same quantity in either direction. MEASURED
	// 2026-12-05: {"key":"k","value":{"x":"<<<<"}} is 32 bytes on the wire and
	// 52 re-marshalled, because json.Marshal HTML-escapes each '<' into a
	// six-byte <; a pretty-printed request is SMALLER re-marshalled,
	// because whitespace is compacted. So the bound is conservative for a
	// request full of HTML-escapable characters and says nothing about the
	// guest's wire size (design 4.3). The wire case is UNMEASURED here
	// (design section 12 item 4).
	maxEncodedWriteRequestBytes = 32 * 1024

	// kvWriteTokenNamespace is this plugin's own fixed prefix, deliberately
	// distinct from auditlog's recordEventStepIDNamespace. Two key sources
	// sharing a prefix can collide by NUL-concatenation ambiguity -- one field
	// containing a NUL hashes like two fields -- which auditlog's own comment
	// explains at length. A separate namespace removes the question.
	kvWriteTokenNamespace = "cleat-kvstore-write-token-v1\x00" //nolint:gosec // G101: a hash domain-separation prefix, not a credential.
)

// writeToken is a namespaced SHA-256 (hex, 64 ASCII bytes) of the tenant, the
// function name, the workflow id, the run id and the step.
//
// The FUNCTION NAME is in the hash, so put and delete at one step never share
// a token. cc.Step is ALREADY the guest step -- engine/plugin_call_context.go
// sets it to guestStepAt(step) before a plugin sees it -- so this hashes it
// verbatim and must not re-derive it (guestStepAt is unexported, and an
// operator audit row inserted before a re-executed write must not shift it;
// cleat#4535).
//
// Empty RunID means NO dedup (row 7a), and the callers test that before
// calling this: a harness that builds its own CallContext leaves RunID empty,
// and refusing such a call would break every writing harness.
func writeToken(tid uuid.UUID, fn, workflowID, runID string, step int) string {
	var buf bytes.Buffer
	buf.WriteString(kvWriteTokenNamespace)
	buf.WriteString(tid.String())
	buf.WriteByte(0)
	buf.WriteString(fn)
	buf.WriteByte(0)
	buf.WriteString(workflowID)
	buf.WriteByte(0)
	buf.WriteString(runID)
	buf.WriteByte(0)
	buf.WriteString(strconv.Itoa(step))
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// Duplicate-key classification
// ---------------------------------------------------------------------------

// sqlErrorNumberer is go-mssqldb's mssql.Error, named structurally rather than
// imported. mssql.Error's own doc invites exactly this ("methods for reading
// the contents of the struct, which allows calling programs to check for
// specific error conditions without having to import this package directly"),
// and plugins/blobstore/background.go uses the same interface for the same
// reason. errors.As matches on method set, not on the concrete type.
//
// PostgreSQL and MySQL have no such method: pq.Error.Code and
// mysql.MySQLError.Number are FIELDS, which a structural interface cannot
// name, so those two drivers are imported here. Two neighbouring plugins
// avoided all three imports (blobstore names the mssql type structurally;
// eventstore matched error text until cleat#4518 S4 gave it this same typed
// classifier), and this file takes two of them because the alternative is
// exactly the text matching CLAUDE.md records as unsound:
// engine/mssql_errors.go lists "workflow input rejected: amount 2601
// exceeds..." classified as a duplicate key, because 2601 appears in the
// message. A number in an error message is not distinctive; the typed field is.
type sqlErrorNumberer interface {
	SQLErrorNumber() int32
}

// isDuplicateKeyError reports whether err is a primary-key or unique-constraint
// violation on d. It is called from exactly ONE place -- the dedup token's
// INSERT -- and deliberately not from the write's error: misclassifying a
// write failure as a duplicate would return another step's stored answer.
//
// The text fallbacks exist because lib/pq's Error() prints the server Message
// and not the SQLSTATE (measured at planning: lib/pq@v1.12.3/error.go), so a
// wrapped or re-shaped error may not carry *pq.Error at all. No bare
// "23505"/"2627"/"2601" text fallback: those digits appear in ordinary business
// data, which is the misclassification above.
func isDuplicateKeyError(err error, d plugin.Dialect) bool {
	if err == nil {
		return false
	}
	var (
		pgErr *pq.Error
		myErr *mysql.MySQLError
		msErr sqlErrorNumberer
	)
	postgres := func() bool {
		if errors.As(err, &pgErr) && string(pgErr.Code) == "23505" {
			return true
		}
		return strings.Contains(err.Error(), "duplicate key")
	}
	mysqlArm := func() bool {
		if errors.As(err, &myErr) && myErr.Number == 1062 {
			return true
		}
		return strings.Contains(err.Error(), "duplicate entry") ||
			strings.Contains(err.Error(), "Duplicate entry")
	}
	mssqlArm := func() bool {
		// 2627 is a primary-key / unique-constraint violation; 2601 is a
		// duplicate-key-row violation of a unique INDEX. A table with a unique
		// index and no explicit constraint reports 2601, so only checking 2627
		// would miss the ordinary case on one schema shape (design 5.4).
		if errors.As(err, &msErr) && (msErr.SQLErrorNumber() == 2627 || msErr.SQLErrorNumber() == 2601) {
			return true
		}
		msg := err.Error()
		return strings.Contains(msg, "cannot insert duplicate key") ||
			strings.Contains(msg, "duplicate key row") ||
			strings.Contains(msg, "violation of primary key") ||
			strings.Contains(msg, "violation of unique key")
	}

	switch d {
	case plugin.DialectPostgres:
		return postgres()
	case plugin.DialectMySQL:
		return mysqlArm()
	case plugin.DialectMSSQL:
		return mssqlArm()
	default:
		// No dialect in the context: accept any of them rather than refusing a
		// duplicate the caller would then surface as a failure.
		return postgres() || mysqlArm() || mssqlArm()
	}
}

// ---------------------------------------------------------------------------
// put
// ---------------------------------------------------------------------------

// PutInput is what a workflow supplies to put.
type PutInput struct {
	Key string `json:"key"`

	// Value is the JSON value to store. A JSON null is a legitimate value and
	// is stored; an ABSENT value is refused. That distinction is real and was
	// MEASURED at planning: {"key":"k"} leaves Value nil, while
	// {"key":"k","value":null} leaves the four bytes `null`.
	Value json.RawMessage `json:"value"`

	// ExpectedVersion turns the write into a conditional one: it succeeds only
	// if the stored version is exactly this value.
	//
	// It must be >= 1 when present. A Java or C# int defaults to 0, and
	// expected_version: 0 read as a conditional would run
	// `UPDATE ... WHERE version = 0`, match nothing and answer
	// written:false, found:false -- a silent no-op that reads like a missing
	// key. Refusing it makes an accidentally-sent zero loud and costs no
	// statement. A nil pointer means absent, not zero.
	ExpectedVersion *int `json:"expected_version,omitempty"`
}

// PutOutput is put's answer. Found means "the key exists after this call, or
// existed when the conditional check ran": true on every write; on a failed
// conditional, !written && !found is a missing key and !written && conflict is
// a version mismatch (design 4.2).
type PutOutput struct {
	Written        bool `json:"written"`
	Created        bool `json:"created,omitempty"`
	Version        int  `json:"version,omitempty"`
	Conflict       bool `json:"conflict,omitempty"`
	CurrentVersion int  `json:"current_version,omitempty"`
	Found          bool `json:"found"`
}

// put writes one key's JSON value, deduplicated by (tenant, function,
// workflow, run, step) when the caller supplies a RunID.
//
// THE WRITE, THE TOKEN INSERT AND THE TOKEN UPDATE ARE ONE TRANSACTION, and
// Commit is inside NO condition. The token is inserted FIRST: with it second, a
// duplicate can reach a false conflict -- A updates 3->4 and commits, B's
// `UPDATE ... WHERE version = 3` was blocked, re-evaluates, matches nothing,
// answers conflict having written nothing, and never meets A's token. With the
// token first, B blocks on the token key and returns A's stored answer (design
// 5.4's worked example).
//
// A NON-WRITING OUTCOME (a conditional mismatch, or a missing key) returns
// after the write step without committing, so the deferred rollback discards
// the token too (row 7c). That is deliberate: a put that conflicts, crashes and
// re-runs may SUCCEED on the second run, because the first run wrote nothing.
// Committing the token there would replay the stored conflict forever.
//
// EMPTY RunID MEANS NO DEDUP (row 7a): no token insert, no lookup, no update,
// and the write proceeds unguarded -- but still commits.
//
// The value is stored in PLAINTEXT. The run's history is sealed; this table is
// not (row 14a), and S5's wrappers inherit that.
func (p *Plugin) put(ctx context.Context, in PutInput) (PutOutput, error) {
	tid, err := p.requireTenant(ctx, "put")
	if err != nil {
		return PutOutput{}, err
	}
	if p.db == nil {
		return PutOutput{}, fmt.Errorf("kvstore: put: no database")
	}

	// Statement-free refusals. They run before Begin so a refusal costs no
	// statement on any dialect, which TestAPutRefusesBeforeAnyStatement pins
	// with a fake whose Begin refuses.
	if in.Key == "" {
		return PutOutput{}, fmt.Errorf("kvstore: put: invalid_input: key is required")
	}
	if len(in.Key) > maxKeyBytes {
		return PutOutput{}, fmt.Errorf("kvstore: put: too_long: key is %d bytes (%d max)", len(in.Key), maxKeyBytes)
	}
	if in.Value == nil {
		return PutOutput{}, fmt.Errorf("kvstore: put: invalid_input: value is required")
	}
	if in.ExpectedVersion != nil && *in.ExpectedVersion <= 0 {
		return PutOutput{}, fmt.Errorf("kvstore: put: invalid_input: expected_version must be >= 1")
	}
	req, err := json.Marshal(in)
	if err != nil {
		return PutOutput{}, fmt.Errorf("kvstore: put: encoding the request: %w", err)
	}
	if len(req) > maxEncodedWriteRequestBytes {
		// N is the RE-MARSHALLED form of the decoded input, not the raw wire
		// request. json.Marshal HTML-escapes <, > and &, so a small request
		// carrying those can measure larger here (52 bytes for a 32-byte wire
		// request, measured at planning). The bound therefore fails closed on
		// that input rather than on its wire size; the wire-size case is
		// UNMEASURED.
		return PutOutput{}, fmt.Errorf("kvstore: put: too_large: re-marshalled request is %d bytes (%d max)",
			len(req), maxEncodedWriteRequestBytes)
	}

	cc := plugin.CallContextFromContext(ctx)
	dedup := cc != nil && cc.RunID != ""
	token := ""
	if dedup {
		token = writeToken(tid, "put", cc.WorkflowID, cc.RunID, cc.Step)
	}

	tx, err := p.db.Begin(ctx)
	if err != nil {
		return PutOutput{}, fmt.Errorf("kvstore: put: beginning the transaction: %w", err)
	}
	// Rollback is a no-op after Commit, and it is what discards the token on
	// every non-committing exit path (including a returned error).
	defer func() { _ = tx.Rollback() }()

	// THE TOKEN INSERT IS BEFORE writePut, and that placement is what the T8c
	// mutant moves. Moving this block to immediately AFTER the writePut call
	// (but before the !wrote check) is the mutant that stays GREEN: a conditional
	// loser inserts its token after its own failed write, hits the duplicate,
	// rolls back and replays, so an answer-only test cannot see the ordering.
	// Moving it instead to AFTER the !wrote return is a different mutant, and it
	// goes RED: the loser answers conflict without ever reaching the insert,
	// which is design 5.4's false-conflict hazard.
	if dedup {
		if _, err := tx.Exec(ctx, insertDedupTokenSQL, tid, token); err != nil {
			if !isDuplicateKeyError(err, p.dialect) {
				return PutOutput{}, fmt.Errorf("kvstore: put: inserting the dedup token: %w", err)
			}
			// The transaction is aborted on PostgreSQL after an error, so it must
			// be rolled back before the stored result can be read.
			_ = tx.Rollback()
			var out PutOutput
			if rerr := p.replayStoredResult(ctx, tid, token, &out); rerr != nil {
				return PutOutput{}, fmt.Errorf("kvstore: put: %w", rerr)
			}
			return out, nil
		}
	}

	out, wrote, err := p.writePut(ctx, tx, tid, in)
	if err != nil {
		return PutOutput{}, fmt.Errorf("kvstore: put: %w", err)
	}
	if !wrote {
		// Row 7c: the deferred rollback discards the token with the no-op write.
		return out, nil
	}
	if dedup {
		b, err := json.Marshal(out)
		if err != nil {
			return PutOutput{}, fmt.Errorf("kvstore: put: encoding the result for the token: %w", err)
		}
		if _, err := tx.Exec(ctx, updateDedupResultSQL, plugin.JSONColumn{Raw: b}, tid, token); err != nil {
			return PutOutput{}, fmt.Errorf("kvstore: put: storing the result on the dedup token: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return PutOutput{}, fmt.Errorf("kvstore: put: committing: %w", err)
	}
	return out, nil
}

// writePut performs put's write inside tx and reports the answer and whether
// the write actually changed a row. A false second return means "return this
// answer WITHOUT committing": the conditional matched no row.
func (p *Plugin) writePut(ctx context.Context, tx plugin.PluginTx, tid uuid.UUID, in PutInput) (PutOutput, bool, error) {
	val := plugin.JSONColumn{Raw: in.Value}
	qk := plugin.QuoteIdent("key", p.dialect)

	if in.ExpectedVersion == nil {
		if p.dialect == plugin.DialectMySQL {
			// MySQL: upsert without RETURNING. rows-affected is 1 for the
			// literal INSERT and 2 for the update branch; our update always
			// changes because it increments version (routes.go:173-207 has the
			// CLIENT_FOUND_ROWS caveat and the measurement).
			rows, err := tx.Exec(ctx, upsertKV.For(p.dialect), tid, in.Key, val)
			if err != nil {
				return PutOutput{}, false, fmt.Errorf("writing key %q: %w", in.Key, err)
			}
			v, err := selectVersionInTx(ctx, tx, qk, tid, in.Key)
			if err != nil {
				return PutOutput{}, false, fmt.Errorf("reading back key %q: %w", in.Key, err)
			}
			return PutOutput{Written: true, Created: rows == 1, Version: v, Found: true}, true, nil
		}
		var v int
		if err := plugin.ScanRow(tx.QueryRow(ctx, upsertKV.For(p.dialect), tid, in.Key, val), &v); err != nil {
			return PutOutput{}, false, fmt.Errorf("writing key %q: %w", in.Key, err)
		}
		return PutOutput{Written: true, Created: v == 1, Version: v, Found: true}, true, nil
	}

	expected := *in.ExpectedVersion
	// Set only on the MySQL arm, which has no RETURNING and therefore has to
	// carry the matched/not-matched fact out of the Exec. The other dialect's
	// arms return above when the UPDATE matched.
	var matched bool
	if p.dialect == plugin.DialectMySQL {
		// MySQL has no RETURNING, so the version is read after the UPDATE, in
		// the same transaction. That is safe here, unlike routes.go's
		// post-commit select that cleat#2890 found racy: this transaction holds
		// the row lock the UPDATE took, so no other writer can move the version
		// between the two statements.
		rows, err := tx.Exec(ctx, updateKVReturning.For(p.dialect), val, tid, in.Key, expected)
		if err != nil {
			return PutOutput{}, false, fmt.Errorf("updating key %q: %w", in.Key, err)
		}
		matched = rows > 0
	} else {
		var v int
		err := plugin.ScanRow(tx.QueryRow(ctx, updateKVReturning.For(p.dialect), val, tid, in.Key, expected), &v)
		switch {
		case err == nil:
			return PutOutput{Written: true, Version: v, Found: true}, true, nil
		case errors.Is(err, sql.ErrNoRows):
			// No row matched; fall through to the discriminator below.
		default:
			return PutOutput{}, false, fmt.Errorf("updating key %q: %w", in.Key, err)
		}
	}

	if matched {
		v, err := selectVersionInTx(ctx, tx, qk, tid, in.Key)
		if err != nil {
			return PutOutput{}, false, fmt.Errorf("reading back key %q: %w", in.Key, err)
		}
		return PutOutput{Written: true, Version: v, Found: true}, true, nil
	}

	// No row matched. A follow-up SELECT in the SAME transaction tells a missing
	// key from a wrong version (design 4.2's discriminator).
	v, err := selectVersionInTx(ctx, tx, qk, tid, in.Key)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return PutOutput{Written: false, Found: false}, false, nil
	case err != nil:
		return PutOutput{}, false, fmt.Errorf("checking key %q after a conditional miss: %w", in.Key, err)
	default:
		return PutOutput{
			Written: false, Conflict: true, CurrentVersion: v, Found: true,
		}, false, nil
	}
}

// selectVersionInTx reads one key's version inside tx. The caller turns
// sql.ErrNoRows into "the key is absent".
func selectVersionInTx(ctx context.Context, tx plugin.PluginTx, qk string, tid uuid.UUID, key string) (int, error) {
	var v int
	err := plugin.ScanRow(tx.QueryRow(ctx,
		`SELECT version FROM kv_store WHERE tenant_id = $1 AND `+qk+` = $2`, tid, key), &v)
	return v, err
}

// ---------------------------------------------------------------------------
// delete
// ---------------------------------------------------------------------------

// DeleteInput is what a workflow supplies to delete.
type DeleteInput struct {
	Key string `json:"key"`
}

// DeleteOutput is delete's answer.
//
// Design 4.1 also lists `found` for delete; here `deleted` is the same fact and
// only one name is emitted, so S5's generated wrappers have one answer to
// carry. The PR records the deviation.
type DeleteOutput struct {
	Deleted bool `json:"deleted"`
}

// delete removes one key, deduplicated exactly as put is.
//
// Token first, delete, token updated with {"deleted":true}, one transaction.
// A MISSING KEY IS A NON-WRITING OUTCOME: it answers deleted:false, writes
// nothing and stores NO token (row 7c), so a crash between that answer and its
// history record may legitimately leave the re-run answering deleted:true --
// the key may exist by the time the step runs again (any writer, including
// another workflow, may have created it), so the re-execution deletes it for
// real. That is row 7c's trade, not a bug.
//
// Empty RunID means no dedup, as for put.
func (p *Plugin) delete(ctx context.Context, in DeleteInput) (DeleteOutput, error) {
	tid, err := p.requireTenant(ctx, "delete")
	if err != nil {
		return DeleteOutput{}, err
	}
	if p.db == nil {
		return DeleteOutput{}, fmt.Errorf("kvstore: delete: no database")
	}
	if in.Key == "" {
		return DeleteOutput{}, fmt.Errorf("kvstore: delete: invalid_input: key is required")
	}
	if len(in.Key) > maxKeyBytes {
		return DeleteOutput{}, fmt.Errorf("kvstore: delete: too_long: key is %d bytes (%d max)", len(in.Key), maxKeyBytes)
	}

	cc := plugin.CallContextFromContext(ctx)
	dedup := cc != nil && cc.RunID != ""
	token := ""
	if dedup {
		token = writeToken(tid, "delete", cc.WorkflowID, cc.RunID, cc.Step)
	}

	tx, err := p.db.Begin(ctx)
	if err != nil {
		return DeleteOutput{}, fmt.Errorf("kvstore: delete: beginning the transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if dedup {
		if _, err := tx.Exec(ctx, insertDedupTokenSQL, tid, token); err != nil {
			if !isDuplicateKeyError(err, p.dialect) {
				return DeleteOutput{}, fmt.Errorf("kvstore: delete: inserting the dedup token: %w", err)
			}
			_ = tx.Rollback()
			var out DeleteOutput
			if rerr := p.replayStoredResult(ctx, tid, token, &out); rerr != nil {
				return DeleteOutput{}, fmt.Errorf("kvstore: delete: %w", rerr)
			}
			return out, nil
		}
	}

	stmt := `DELETE FROM kv_store WHERE tenant_id = $1 AND ` +
		plugin.QuoteIdent("key", p.dialect) + ` = $2`
	rows, err := tx.Exec(ctx, stmt, tid, in.Key)
	if err != nil {
		return DeleteOutput{}, fmt.Errorf("kvstore: delete: deleting key %q: %w", in.Key, err)
	}
	if rows == 0 {
		// Row 7c: no write, no token. The deferred rollback discards the token.
		return DeleteOutput{Deleted: false}, nil
	}

	if dedup {
		b, err := json.Marshal(DeleteOutput{Deleted: true})
		if err != nil {
			return DeleteOutput{}, fmt.Errorf("kvstore: delete: encoding the result for the token: %w", err)
		}
		if _, err := tx.Exec(ctx, updateDedupResultSQL, plugin.JSONColumn{Raw: b}, tid, token); err != nil {
			return DeleteOutput{}, fmt.Errorf("kvstore: delete: storing the result on the dedup token: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return DeleteOutput{}, fmt.Errorf("kvstore: delete: committing: %w", err)
	}
	return DeleteOutput{Deleted: true}, nil
}

// replayStoredResult reads a committed token's stored answer into dst, on the
// caller's original (tenant-marked) context, after the failed transaction has
// been rolled back.
//
// None of its three failure states returns a ZERO answer to the workflow. A
// zero PutOutput handed back as a replay would read as "nothing was written",
// which is the class CLAUDE.md records as a mechanism that reads as done while
// answering the wrong thing.
func (p *Plugin) replayStoredResult(ctx context.Context, tid uuid.UUID, token string, dst any) error {
	var raw plugin.JSONColumn
	err := plugin.ScanRow(p.db.QueryRow(ctx, selectDedupResultSQL, tid, token), &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("replaying a re-execution: the dedup token row vanished between the collision and the read (it cannot be swept for 30 days, so this is a bug): %w", err)
	}
	if err != nil {
		return fmt.Errorf("replaying a re-execution: reading the dedup token: %w", err)
	}
	if len(raw.Raw) == 0 {
		return fmt.Errorf("replaying a re-execution: the dedup token has no stored result, which cannot happen because the token update and the write commit together")
	}
	if err := json.Unmarshal(raw.Raw, dst); err != nil {
		return fmt.Errorf("replaying a re-execution: decoding the stored result: %w", err)
	}
	return nil
}
