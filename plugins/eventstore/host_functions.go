package eventstore

// The workflow-callable reads and writes of cleat#4518, plus this plugin's one
// copy of the tenant refusal (design row 9 of
// docs/design/workflow-callable-storage.md).
//
// read is a page of a stream's events. append is a single event write carrying
// a dedup token: a re-execution of the same step collides on the token and
// replays the recorded sequence instead of writing a second event. The HTTP
// routes in routes.go are unchanged and do not use the token.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/cleat-team/cleat/plugin"
)

const (
	// maxEncodedResponseBytes is the owner's cap (design row 5, answered
	// 2026-12-04): the ENCODED response, measured after json.Marshal, for read
	// and for append. It is an INVARIANT: no response either function returns
	// may exceed it.
	maxEncodedResponseBytes = 32 * 1024

	// readPageByteBudget is this plan's page budget, chosen under the owner's
	// row-5b rule ("a byte budget on the encoded page BELOW the cap in row 5").
	// The owner set the rule; 24 KiB is this plan's value for it, matching
	// plugins/kvstore/host_functions.go's listPageByteBudget. A stop condition,
	// not the invariant; the cap still applies to every page.
	readPageByteBudget = 24 * 1024

	readMaxItems = 100 // row 5b: at most 100 items, whichever comes first

	// maxStreamIDBytes is what THIS FUNCTION accepts (row 5c), a BYTE bound:
	// len(id) > 255 accepts exactly 255 bytes and refuses 256. The HTTP path
	// stores a stream id with no length check at all, so a stored id may be
	// longer -- the same reasoning as kvstore's maxKeyBytes.
	maxStreamIDBytes = 255
)

var _ plugin.HasHostFunctions = (*Plugin)(nil)

// RegisterHostFunctions registers the workflow-callable reads and writes. The
// plugin name is implicit ("eventstore"), as it is for every sibling plugin.
//
// read carries row 6: Idempotent true and SameValueOnReplay false, so a replay
// serves the recorded answer rather than a page the stream may since have
// grown.
//
// append is NOT Idempotent (design 5.2): a second run is a real second effect,
// and what makes a re-execution safe is the dedup token, not the declaration.
func (p *Plugin) RegisterHostFunctions(scope plugin.FuncRegistry) error {
	if scope == nil {
		return fmt.Errorf("eventstore: nil function registry")
	}
	if err := plugin.RegisterTyped(scope, plugin.FuncOptions{
		Name: "read", Idempotent: true, SameValueOnReplay: false,
	}, p.read); err != nil {
		return err
	}
	return plugin.RegisterTyped(scope, plugin.FuncOptions{
		Name: "append", Idempotent: false, SameValueOnReplay: false,
	}, p.append)
}

// AppendOutput is the wire answer for append: the sequence the event was
// written at. appendOnce marshals it into the token's stored result, and
// append returns it (or the stored one, on a re-execution).
type AppendOutput struct {
	Sequence int64 `json:"sequence"`
}

// errDuplicateAppendToken marks a dedup token collision: this step has already
// run and committed. appendOnce returns it WRAPPED around the driver's
// duplicate error, and both consumers check it with errors.Is before any text
// match -- isRetryableAppendError answers false (a retry would write a second
// event) and append replays the stored result instead of writing.
var errDuplicateAppendToken = errors.New("eventstore: duplicate append dedup token")

// sqlErrorNumberer is go-mssqldb's mssql.Error, named structurally rather than
// imported, exactly as plugins/kvstore/host_functions.go does: mssql.Error's
// own doc invites it, and errors.As matches on method set.
type sqlErrorNumberer interface {
	SQLErrorNumber() int32
}

// isDuplicateKeyError reports whether err is a primary-key or unique-constraint
// violation on d. It is called from exactly ONE place -- the dedup token's
// INSERT in appendOnce -- and deliberately not from the event insert:
// misclassifying a write failure as a duplicate would replay another step's
// stored answer.
//
// The text fallbacks exist because lib/pq's Error() prints the server Message
// and not the SQLSTATE, so a wrapped or re-shaped error may not carry
// *pq.Error at all. No bare "23505"/"2627"/"2601" text fallback: those digits
// appear in ordinary business data (engine/mssql_errors.go records "amount
// 2601 exceeds..." classified as a duplicate key), which is the
// misclassification the typed field exists to avoid.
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
		// would miss the ordinary case on one schema shape.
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

// requireTenant is this plugin's one copy of the tenant refusal (design row 9:
// one private helper per storage plugin, no new public plugin API). It runs
// BEFORE ANY STATEMENT on every dialect, so MySQL -- which has no row-level
// policy -- refuses identically to PostgreSQL.
//
// It runs before the p.db == nil check as well, which is a deliberate
// difference from auditlog: row 9 requires the refusal before any statement on
// every dialect, and running it first makes it provable with no database at
// all -- no test can pass because a nil-db check, or PostgreSQL's policy,
// refused instead of this helper.
func (p *Plugin) requireTenant(ctx context.Context, fn string) (uuid.UUID, error) {
	cc := plugin.CallContextFromContext(ctx)
	if cc == nil || cc.TenantID == "" {
		return uuid.Nil, fmt.Errorf("eventstore: %s: no tenant context", fn)
	}
	tid, err := uuid.Parse(cc.TenantID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("eventstore: %s: tenant %q is not a UUID: %w", fn, cc.TenantID, err)
	}
	return tid, nil
}

// ReadInput is what a workflow supplies to read.
type ReadInput struct {
	StreamID string `json:"stream_id"`

	// FromSequence is EXCLUSIVE: the page starts after it (queryStreamPage's
	// `sequence > $3`). Sequences start at 1, so 0 means "from the beginning".
	FromSequence int64 `json:"from_sequence,omitempty"`

	// Limit is the requested page size; <= 0 or > 100 means 100 (row 5b).
	Limit int `json:"limit,omitempty"`

	// MaxBytes is the page's encoded byte budget; <= 0 means readPageByteBudget
	// and it is clamped to maxEncodedResponseBytes. It is a PREFERENCE below the
	// cap: a single entry too large to deliver is still reported (see
	// ReadEntry.TooLarge), because dropping it would strand the caller.
	MaxBytes int `json:"max_bytes,omitempty"`
}

// ReadEntry is one event in a page.
//
// TooLarge means this entry does not fit a page at the requested byte budget,
// which is below the 32 KiB response cap -- so an entry of, say, 26 KiB comes
// back TooLarge with Size 26000 even though it is under the cap. Event is
// ABSENT on a TooLarge entry: a truncated body is never returned (row 5a).
type ReadEntry struct {
	Sequence  int64           `json:"sequence"`
	Event     json.RawMessage `json:"event,omitempty"`
	CreatedAt time.Time       `json:"created_at"`

	// TooLarge reports that the entry could not be delivered within the page
	// budget; Event is omitted and Size is the magnitude.
	//
	// One narrow band looks surprising and is deliberate: Size can be BELOW the
	// caller's max_bytes. Size is the entry's own encoded length, while the page
	// measurement that rejected it also carries the envelope and the cursor, so
	// an entry of 24,500 bytes against a 24,576-byte budget can come back
	// TooLarge with Size 24,500. At that max_bytes its body is unreachable --
	// the caller recovers it by retrying with a larger max_bytes, up to the
	// 32 KiB response cap (row 5a/5b).
	TooLarge bool `json:"too_large,omitempty"`

	// Size is the entry's OWN encoded length as it would have been emitted
	// normally -- len(json.Marshal(ReadEntry{Sequence, Event, CreatedAt})) --
	// not any dialect's stored length. It is present only on a TooLarge entry,
	// where the flag is authoritative and Size is the magnitude (row 5a).
	Size int `json:"size,omitempty"`
}

// ReadOutput is one page. Events is [] when empty, never null.
type ReadOutput struct {
	Events []ReadEntry `json:"events"`

	// Next is the sequence to pass as from_sequence for the next page, or 0
	// when this page reached the end of the stream.
	Next int64 `json:"next,omitempty"`
}

// read returns one page of a stream's events in sequence order.
//
// The page stops at readMaxItems entries or when adding the next entry would
// put the ENCODED page (with its real cursor, Next) over the requested byte
// budget, whichever comes first (row 5b). An event that cannot be delivered as
// a normal entry is not dropped: it comes back as a TooLarge entry carrying
// its size and no body, with Next advanced past it when a following event
// exists (row 5a). Emitting it rather than an empty page is what keeps the
// cursor moving -- an empty page with no Next would be a stuck paging loop.
//
// Every measurement is on json.Marshal output, not on stored bytes, because
// encoding/json HTML-escapes <, > and & inside a RawMessage, so a stored event
// can encode larger than it is stored (kvstore MEASURED 32 wire bytes -> 52
// re-marshalled).
func (p *Plugin) read(ctx context.Context, in ReadInput) (ReadOutput, error) {
	tid, err := p.requireTenant(ctx, "read")
	if err != nil {
		return ReadOutput{}, err
	}
	if p.db == nil {
		return ReadOutput{}, fmt.Errorf("eventstore: read: no database")
	}

	// Statement-free refusals, before any statement on any dialect (row 5c).
	if in.StreamID == "" {
		return ReadOutput{}, fmt.Errorf("eventstore: read: invalid_input: stream_id is required")
	}
	if len(in.StreamID) > maxStreamIDBytes {
		return ReadOutput{}, fmt.Errorf("eventstore: read: too_long: stream_id is %d bytes (%d max)",
			len(in.StreamID), maxStreamIDBytes)
	}

	limit := in.Limit
	if limit <= 0 || limit > readMaxItems {
		limit = readMaxItems
	}
	budget := in.MaxBytes
	if budget <= 0 {
		budget = readPageByteBudget
	}
	if budget > maxEncodedResponseBytes {
		budget = maxEncodedResponseBytes
	}

	// limit+1 rows prove that a next page exists, exactly as list does.
	rows, err := p.db.Query(ctx, queryStreamPage.For(p.dialect),
		tid, in.StreamID, in.FromSequence, limit+1)
	if err != nil {
		return ReadOutput{}, fmt.Errorf("eventstore: read: reading stream %q: %w", in.StreamID, err)
	}
	// A tenant-scoped Query holds its transaction until the rows end, so an
	// early break without this leaks one.
	defer rows.Close()

	var (
		pending *ReadEntry // the one-row lookahead
		entries = make([]ReadEntry, 0, limit)
		next    int64
	)

	// readRow consumes pending first, then rows.Next()+Scan. A Scan failure is
	// an ERROR, not end of stream: database/sql reports Next failures through
	// rows.Err() and Scan failures through nothing at all.
	readRow := func() (ReadEntry, bool, error) {
		if pending != nil {
			r := *pending
			pending = nil
			return r, true, nil
		}
		if !rows.Next() {
			return ReadEntry{}, false, nil
		}
		var (
			e  ReadEntry
			ec plugin.JSONColumn // string on SQL Server, []byte elsewhere (cleat#2257)
		)
		if err := rows.Scan(&e.Sequence, &ec, &e.CreatedAt); err != nil {
			return ReadEntry{}, false, err
		}
		e.Event = ec.Raw
		return e, true, nil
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
			return ReadOutput{}, fmt.Errorf("eventstore: read: reading stream %q: %w", in.StreamID, err)
		}
		if !ok {
			break // clean end of stream: next stays 0
		}
		if len(entries) == limit {
			// Item bound: r was read and is NOT included, so the next page
			// starts strictly after the last DELIVERED entry and then delivers r.
			next = entries[len(entries)-1].Sequence
			break
		}

		more, err := peek()
		if err != nil {
			return ReadOutput{}, fmt.Errorf("eventstore: read: reading stream %q: %w", in.StreamID, err)
		}

		// The page EXACTLY as it would be delivered if it ended with r: the
		// real cursor is in the measurement, so no reserve constant stands in
		// for it. Measured on a COPY, because append on the live slice may
		// share its backing array.
		meas := make([]ReadEntry, len(entries)+1)
		copy(meas, entries)
		meas[len(entries)] = r
		page := ReadOutput{Events: meas}
		if more {
			page.Next = r.Sequence
		}
		b, err := json.Marshal(page)
		if err != nil {
			return ReadOutput{}, fmt.Errorf("eventstore: read: encoding the page: %w", err)
		}

		if len(b) <= budget {
			entries = append(entries, r)
			continue
		}

		// Over the page budget.
		if len(entries) > 0 {
			// Stop BEFORE r: r is delivered first on the next page, so the
			// cursor is the last DELIVERED entry's and nothing is skipped.
			next = entries[len(entries)-1].Sequence
			break
		}

		// r would be the page's FIRST entry and it does not fit even alone.
		// Emit it in its too-large form; never a truncated body (row 5a).
		if more {
			next = r.Sequence // reach the FOLLOWING small event via next
		}
		entry, err := tooLargeReadEntry(r, next)
		if err != nil {
			return ReadOutput{}, err
		}
		entries = append(entries, entry)
		break
	}

	if err := rows.Err(); err != nil { // Next() errors only; Scan errors are above
		return ReadOutput{}, fmt.Errorf("eventstore: read: reading stream %q: %w", in.StreamID, err)
	}

	out := ReadOutput{Events: entries, Next: next}

	// THE CAP IS AN INVARIANT, enforced rather than argued. budget <= cap and
	// every measurement above includes the cursor, so this can only fire if a
	// future edit breaks that; if it does, deliver less rather than breach the
	// cap. It must never be the mechanism that makes the cap true.
	b, err := json.Marshal(out)
	if err != nil {
		return ReadOutput{}, fmt.Errorf("eventstore: read: encoding the response: %w", err)
	}
	if len(b) > maxEncodedResponseBytes && len(out.Events) > 0 {
		logger := p.logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Error("eventstore: read: page exceeded the response cap; truncating",
			"stream_id", in.StreamID, "encoded", len(b), "cap", maxEncodedResponseBytes,
			"entries", len(out.Events))
		out.Events = out.Events[:len(out.Events)-1]
		if len(out.Events) == 0 {
			// A one-entry page that cannot be delivered under the cap. Next = 0
			// would tell the caller the stream ENDED with that event unread, so
			// refuse instead of returning a page that silently loses an event.
			return ReadOutput{}, fmt.Errorf(
				"eventstore: read: a one-event page for stream %q exceeds the %d-byte response cap; this is an invariant violation, not a page bound",
				in.StreamID, maxEncodedResponseBytes)
		}
		out.Next = out.Events[len(out.Events)-1].Sequence
	}
	return out, nil
}

// tooLargeReadEntry builds the entry read emits for an event that cannot be
// delivered within the page budget. Size is the entry's own encoded length as
// it would have been emitted normally, and the returned form is measured WITH
// THE REAL CURSOR against the response cap before it is returned: even this
// form must not breach the invariant.
func tooLargeReadEntry(r ReadEntry, next int64) (ReadEntry, error) {
	normal, err := json.Marshal(ReadEntry{Sequence: r.Sequence, Event: r.Event, CreatedAt: r.CreatedAt})
	if err != nil {
		return ReadEntry{}, fmt.Errorf("eventstore: read: encoding a too-large entry: %w", err)
	}
	entry := ReadEntry{Sequence: r.Sequence, CreatedAt: r.CreatedAt, TooLarge: true, Size: len(normal)}
	b, err := json.Marshal(ReadOutput{Events: []ReadEntry{entry}, Next: next})
	if err != nil {
		return ReadEntry{}, fmt.Errorf("eventstore: read: encoding a too-large entry: %w", err)
	}
	if len(b) > maxEncodedResponseBytes {
		return ReadEntry{}, fmt.Errorf(
			"eventstore: read: an entry of %d bytes cannot be delivered, even in its too-large form, within the %d-byte response cap",
			entry.Size, maxEncodedResponseBytes)
	}
	return entry, nil
}

// ---------------------------------------------------------------------------
// append
// ---------------------------------------------------------------------------

const (
	// maxEncodedWriteRequestBytes is the owner's cap (design row 5, answered
	// 2026-12-04): an append's REQUEST, measured after json.Marshal of the
	// decoded input. 32 KiB, the same owner value as maxEncodedResponseBytes.
	//
	// It is measured on the re-encoded request, not on the guest's wire bytes,
	// and the two are not the same quantity in either direction: json.Marshal
	// HTML-escapes <, > and &, so a small request carrying those measures
	// larger here (keeper: kvstore MEASURED 32 wire bytes -> 52 re-marshalled).
	// The bound therefore fails closed on that input; the wire-size case is
	// UNMEASURED (design section 12 item 4).
	maxEncodedWriteRequestBytes = 32 * 1024

	// appendTokenNamespace is this plugin's own fixed prefix, deliberately
	// distinct from kvstore's and auditlog's token namespaces. Two key sources
	// sharing a prefix can collide by NUL-concatenation ambiguity -- one field
	// containing a NUL hashes like two fields -- so a separate namespace
	// removes the question.
	appendTokenNamespace = "cleat-eventstore-append-token-v1\x00" //nolint:gosec // G101: a hash domain-separation prefix, not a credential.

	// maxHostAppendAttempts mirrors handleAppend's maxAppendAttempts
	// (routes.go). Duplicated rather than hoisted because CONTRACT limits
	// routes.go to appendOnce and isRetryableAppendError.
	//
	// The backoff schedule is the same one routes.go uses: start at 5ms, sleep
	// half plus a jittered half, double, cap at 100ms. It is a CHOSEN shape,
	// not measured here: 32 attempts of that schedule spend under ~3s of sleep
	// before the final error, which is bounded against a workflow's per-call
	// budget. There is no measured precedent to cite -- kvstore's host path has
	// no retry loop at all -- so this is DERIVED arithmetic on a chosen bound.
	maxHostAppendAttempts = 32
)

// AppendInput is what a workflow supplies to append.
type AppendInput struct {
	StreamID string `json:"stream_id"`

	// Event is the JSON value to append. A JSON null is a legitimate value and
	// is stored; an ABSENT event is refused. The distinction is real:
	// {"stream_id":"s"} leaves Event nil, while {"stream_id":"s","event":null}
	// leaves the four bytes `null`.
	Event json.RawMessage `json:"event"`
}

// appendToken is a namespaced SHA-256 (hex, 64 ASCII bytes) of the tenant, the
// function name, the workflow id, the run id and the step.
//
// THE FUNCTION NAME IS IN THE HASH, so read and append at one step never share
// a token -- and a future write function cannot collide with either. The
// namespace is this plugin's own, so no other key source can collide by
// NUL-concatenation ambiguity (see appendTokenNamespace).
//
// cc.Step is ALREADY the guest step -- engine/plugin_call_context.go sets it
// to guestStepAt(step) before a plugin sees it -- so this hashes it verbatim
// and must not re-derive it.
//
// EMPTY RunID MEANS NO DEDUP (design row 7a): the callers test that before
// calling this, and an append with an empty RunID proceeds unguarded. A
// harness that builds its own CallContext leaves RunID empty, so refusing such
// a call would break every writing harness.
func appendToken(tid uuid.UUID, fn, workflowID, runID string, step int) string {
	var buf bytes.Buffer
	buf.WriteString(appendTokenNamespace)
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

// append writes one event to a stream, deduplicated by
// (tenant, function, workflow, run, step) when the caller supplies a RunID.
//
// THE TOKEN MAKES A RE-EXECUTION SAFE, not the declaration: the call is
// recorded as not Idempotent because a second run is a real second effect. On a
// token collision appendOnce returns errDuplicateAppendToken having written
// nothing, and this function replays the stored answer instead of writing a
// second event. Empty RunID means no dedup (row 7a).
//
// The event is stored in PLAINTEXT. The run's history is sealed; this table is
// not (row 14a), and S5's wrappers inherit that.
func (p *Plugin) append(ctx context.Context, in AppendInput) (AppendOutput, error) {
	tid, err := p.requireTenant(ctx, "append")
	if err != nil {
		return AppendOutput{}, err
	}
	if p.db == nil {
		return AppendOutput{}, fmt.Errorf("eventstore: append: no database")
	}

	// Statement-free refusals. They run before Begin so a refusal costs no
	// statement on any dialect, which TestAppendRefusesBeforeAnyStatement pins
	// with a fake whose Begin refuses.
	if in.StreamID == "" {
		return AppendOutput{}, fmt.Errorf("eventstore: append: invalid_input: stream_id is required")
	}
	if len(in.StreamID) > maxStreamIDBytes {
		return AppendOutput{}, fmt.Errorf("eventstore: append: too_long: stream_id is %d bytes (%d max)",
			len(in.StreamID), maxStreamIDBytes)
	}
	if in.Event == nil {
		return AppendOutput{}, fmt.Errorf("eventstore: append: invalid_input: event is required")
	}
	if len(in.Event) > p.config.MaxEventSize {
		return AppendOutput{}, fmt.Errorf("eventstore: append: too_large: event is %d bytes (%d max)",
			len(in.Event), p.config.MaxEventSize)
	}
	// The request cap is measured on the RE-MARSHALLED form of the decoded
	// input; json.Marshal HTML-escapes <, > and &, so this is conservative for
	// a request full of them. The wire-size case is UNMEASURED.
	req, err := json.Marshal(in)
	if err != nil {
		return AppendOutput{}, fmt.Errorf("eventstore: append: encoding the request: %w", err)
	}
	if len(req) > maxEncodedWriteRequestBytes {
		return AppendOutput{}, fmt.Errorf("eventstore: append: too_large: re-marshalled request is %d bytes (%d max)",
			len(req), maxEncodedWriteRequestBytes)
	}

	cc := plugin.CallContextFromContext(ctx)
	dedup := cc != nil && cc.RunID != ""
	token := ""
	if dedup {
		token = appendToken(tid, "append", cc.WorkflowID, cc.RunID, cc.Step)
	}

	// The quota (row 11), checked before the write and after the token is
	// derived, in ONE statement per dialect. It is a soft growth bound, not a
	// lock: two concurrent appends can both pass it.
	//
	// A RE-EXECUTION WHOSE WRITE ALREADY HAPPENED must answer its stored
	// result, not a refusal for a write that committed (decision D3): if the
	// tenant has crossed the bound since the first execution, replay the token
	// first and refuse only when there is none.
	count, used, uerr := p.usage(ctx, tid)
	if uerr != nil {
		return AppendOutput{}, fmt.Errorf("eventstore: append: reading quota: %w", uerr)
	}
	if count+1 > appendEventQuota || used+int64(len(in.Event)) > appendByteQuota {
		if dedup {
			var out AppendOutput
			ok, rerr := p.replayIfStored(ctx, tid, token, &out)
			if rerr != nil {
				return AppendOutput{}, fmt.Errorf("eventstore: append: %w", rerr)
			}
			if ok {
				return out, nil
			}
		}
		return AppendOutput{}, fmt.Errorf("eventstore: append: quota: tenant is at %d events / %d bytes", count, used)
	}

	// The write rate (row 13), after the quota and before the write. Like the
	// quota refusal, a re-execution answers its stored result rather than
	// refusing a write that happened (D3).
	if !p.allowAppend(tid) {
		if dedup {
			var out AppendOutput
			ok, rerr := p.replayIfStored(ctx, tid, token, &out)
			if rerr != nil {
				return AppendOutput{}, fmt.Errorf("eventstore: append: %w", rerr)
			}
			if ok {
				return out, nil
			}
		}
		return AppendOutput{}, fmt.Errorf("eventstore: append: rate_limited: tenant is over %g writes/s", appendRatePerSecond)
	}

	var seq int64
	var lastErr error
	backoff := 5 * time.Millisecond
	const maxBackoff = 100 * time.Millisecond
	for attempt := 1; attempt <= maxHostAppendAttempts; attempt++ {
		lastErr = p.appendOnce(ctx, tid, in.StreamID, in.Event, token, &seq)
		if lastErr == nil {
			return AppendOutput{Sequence: seq}, nil
		}
		// BEFORE the text-based retry test: a token collision wraps the
		// driver's duplicate text, which isRetryableAppendError would answer
		// true for, and a retry would write a second event.
		if errors.Is(lastErr, errDuplicateAppendToken) {
			var out AppendOutput
			if rerr := p.replayStoredResult(ctx, tid, token, &out); rerr != nil {
				return AppendOutput{}, fmt.Errorf("eventstore: append: %w", rerr)
			}
			return out, nil
		}
		if !isRetryableAppendError(lastErr) {
			return AppendOutput{}, fmt.Errorf("eventstore: append: %w", lastErr)
		}
		if attempt < maxHostAppendAttempts {
			//nolint:gosec // G404: retry-backoff jitter, not a security context.
			jitter := time.Duration(rand.Int64N(int64(backoff)))
			time.Sleep(backoff/2 + jitter)
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
	return AppendOutput{}, fmt.Errorf("eventstore: append: gave up after %d attempts: %w", maxHostAppendAttempts, lastErr)
}

// replayStoredResult reads a committed token's stored answer into dst, on the
// caller's original (tenant-marked) context, after the failed transaction has
// been rolled back.
//
// None of its three failure states returns a ZERO answer to the workflow. A
// zero AppendOutput handed back as a replay would read as "sequence 0", which
// is the class CLAUDE.md records as a mechanism that reads as done while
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
		return fmt.Errorf("replaying a re-execution: the dedup token has no stored result, which cannot happen because the token update and the event insert commit together")
	}
	if err := json.Unmarshal(raw.Raw, dst); err != nil {
		return fmt.Errorf("replaying a re-execution: decoding the stored result: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// The per-tenant quota (design row 11)
// ---------------------------------------------------------------------------

// The owner's quota (row 11, answered 2026-12-04), checked on append before the
// write. Vars rather than constants so a test can lower them.
//
// "KEYS" ARE EVENTS, not streams: every append adds exactly one event row, so
// an event count is the growth bound; every stream created by append has at
// least one event, so a 100,000-event ceiling also bounds streams to 100,000. A
// stream count alone bounds neither.
//
// The byte quantity is per dialect and the arms are not byte-identical:
// PostgreSQL measures the rendered JSONB text, MySQL the UTF-8 bytes of the
// LONGTEXT, SQL Server the UTF-16 bytes of the NVARCHAR. No cross-dialect byte
// identity is claimed.
var (
	appendEventQuota int64 = 100_000   // row 11
	appendByteQuota  int64 = 256 << 20 // 268,435,456 bytes
)

// eventStreamUsage is the quota's ONE statement per dialect -- never a scan in
// Go. The casts keep the scan types stable: PostgreSQL's SUM(bigint) is
// numeric, and SQL Server's SUM(int) is int, which a tenant far over the quota
// would overflow; CAST(... AS BIGINT) removes that.
var eventStreamUsage = plugin.Query{
	Default: `SELECT COUNT(*), CAST(COALESCE(SUM(octet_length(event::text)), 0) AS BIGINT)
FROM event_stream WHERE tenant_id = $1`,
	MySQL: `SELECT COUNT(*), CAST(COALESCE(SUM(LENGTH(event)), 0) AS SIGNED)
FROM event_stream WHERE tenant_id = $1`,
	MSSQL: `SELECT COUNT_BIG(*), COALESCE(SUM(CAST(DATALENGTH(event) AS BIGINT)), 0)
FROM event_stream WHERE tenant_id = $1`,
}

// usage runs eventStreamUsage for one tenant and returns (events, stored
// bytes).
func (p *Plugin) usage(ctx context.Context, tid uuid.UUID) (count, bytes int64, err error) {
	err = plugin.ScanRow(p.db.QueryRow(ctx, eventStreamUsage.For(p.dialect), tid), &count, &bytes)
	return count, bytes, err
}

// replayIfStored reads a token's stored answer into dst when one EXISTS and
// reports whether it did.
//
// Absence is the EXPECTED answer on the quota refusal path (decision D3): the
// first execution may never have reached the write, in which case the refusal
// is correct. A row with a NULL result also reports false, never a zero answer.
// This is the OPPOSITE contract from replayStoredResult, and only this one is
// correct here.
func (p *Plugin) replayIfStored(ctx context.Context, tid uuid.UUID, token string, dst any) (bool, error) {
	var raw plugin.JSONColumn
	err := plugin.ScanRow(p.db.QueryRow(ctx, selectDedupResultSQL, tid, token), &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the dedup token: %w", err)
	}
	if len(raw.Raw) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(raw.Raw, dst); err != nil {
		return false, fmt.Errorf("decoding the stored result: %w", err)
	}
	return true, nil
}

// ---------------------------------------------------------------------------
// The write rate (design row 13)
// ---------------------------------------------------------------------------

// appendRatePerSecond is the owner's per-tenant write rate (row 13, answered
// 2026-12-04): 50 writes a second, burst 50. A var so a test can tighten it.
var appendRatePerSecond = 50.0

// rateBucket is one tenant's token bucket: capacity and refill are both
// appendRatePerSecond, so a steady 50/s is admitted and a burst of 50 is
// allowed after an idle period.
type rateBucket struct {
	tokens float64
	last   time.Time
}

// allowAppend takes one token from the tenant's bucket and reports whether the
// append may proceed.
//
// HONEST SCOPE: the bucket bounds ONE WORKER PROCESS. N worker processes bound
// a tenant at N x appendRatePerSecond. A shared bucket would need a table and a
// statement per append; row 13 licenses deferring that only with this residual
// written down, and the cross-process claim is UNMEASURED. The map grows one
// small entry per tenant that has ever appended.
func (p *Plugin) allowAppend(tid uuid.UUID) bool {
	p.rateMu.Lock()
	defer p.rateMu.Unlock()

	now := time.Now
	if p.now != nil {
		now = p.now
	}
	t := now()
	if p.rateBuckets == nil {
		p.rateBuckets = make(map[uuid.UUID]*rateBucket)
	}
	b := p.rateBuckets[tid]
	if b == nil {
		b = &rateBucket{tokens: appendRatePerSecond, last: t}
		p.rateBuckets[tid] = b
	}
	if elapsed := t.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * appendRatePerSecond
		if b.tokens > appendRatePerSecond {
			b.tokens = appendRatePerSecond
		}
	}
	b.last = t
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
