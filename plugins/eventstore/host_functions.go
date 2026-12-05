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
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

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
	return plugin.RegisterTyped(scope, plugin.FuncOptions{
		Name: "read", Idempotent: true, SameValueOnReplay: false,
	}, p.read)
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
		out.Events = out.Events[:len(out.Events)-1]
		if len(out.Events) > 0 {
			out.Next = out.Events[len(out.Events)-1].Sequence
		} else {
			out.Next = 0
		}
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
			"eventstore: read: an entry of %d bytes cannot be resumed past within the %d-byte response cap",
			entry.Size, maxEncodedResponseBytes)
	}
	return entry, nil
}
