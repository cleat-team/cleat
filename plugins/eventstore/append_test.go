package eventstore

// append: the dedup token end to end (design 5.6), the empty-RunID rule, the
// request cap, the tenant bound, and the statement-free refusals.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// TestATokenCollisionReturnsTheStoredSequenceAndOneEvent is requirement 4(i)
// and 4(v): a second execution of one step collides on its token, rolls back
// (its own insert included), reads the stored answer in a fresh statement, and
// writes NO second event. event_stream_head does not move.
//
// The mutant is the SAVEPOINT-and-fall-through: swallow the duplicate, roll
// back to a savepoint and carry on writing. The head upsert then advances 1->2
// and a second event lands at sequence 2, so both the event count and the head
// assertion go red -- for the reason the PR states, not a compile error.
func TestATokenCollisionReturnsTheStoredSequenceAndOneEvent(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "collision-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })
			ctx := dedupCtx(tid, "wf-collision", "run-collision", 7)

			first, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("first append: %v", err)
			}
			if first.Sequence != 1 {
				t.Fatalf("first sequence = %d, want 1", first.Sequence)
			}

			second, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("re-execution returned an error instead of the stored answer: %v", err)
			}
			if second != first {
				t.Errorf("re-execution answered %+v, want the stored %+v", second, first)
			}
			if n := countESEvents(t, p, tid, streamID); n != 1 {
				t.Errorf("%d event rows after a re-execution, want exactly 1 (a second event was written)", n)
			}
			if got := headSequence(t, p, tid, streamID); got != 1 {
				t.Errorf("event_stream_head = %d after a re-execution, want 1 (it moved)", got)
			}
			if n := countESDedupRows(t, p, tid); n != 1 {
				t.Errorf("%d dedup token rows, want 1", n)
			}
		})
	}
}

// TestAReExecutionAfterARestartReturnsTheStoredSequence (ii) proves the answer
// comes from the DATABASE, not from anything the first Plugin held in memory:
// a fresh Plugin over the same DB answers the same sequence.
//
// The mutant is to remove the token INSERT from appendOnce: the second call
// writes sequence 2 and this goes red.
func TestAReExecutionAfterARestartReturnsTheStoredSequence(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "restart-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })
			ctx := dedupCtx(tid, "wf-restart", "run-restart", 2)

			first, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("first append: %v", err)
			}

			// A fresh Plugin over the same database: no shared in-memory state.
			restarted := &Plugin{
				db:      p.db,
				dialect: p.dialect,
				logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
				config:  Config{MaxEventSize: 1 << 20},
			}
			second, err := restarted.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("re-execution on a fresh plugin: %v", err)
			}
			if second != first {
				t.Errorf("fresh plugin answered %+v, want the stored %+v", second, first)
			}
			if n := countESEvents(t, p, tid, streamID); n != 1 {
				t.Errorf("%d event rows, want 1", n)
			}
			if n := countESDedupRows(t, p, tid); n != 1 {
				t.Errorf("%d dedup token rows, want 1", n)
			}
		})
	}
}

// TestAnEmptyRunIDAppendsWithoutDedup pins row 7a: an empty RunID means NO
// dedup, so two calls write two events rather than collapsing into one.
//
// The mutant is to dedup on an empty RunID; the two calls then share a token
// and the second replays the first.
func TestAnEmptyRunIDAppendsWithoutDedup(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "norunid-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })
			ctx := dedupCtx(tid, "wf-norunid", "", 1)

			first, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("first append: %v", err)
			}
			second, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("second append: %v", err)
			}
			if first.Sequence == second.Sequence {
				t.Errorf("both appends answered sequence %d; an empty RunID must not dedup", first.Sequence)
			}
			if n := countESEvents(t, p, tid, streamID); n != 2 {
				t.Errorf("%d event rows, want 2", n)
			}
			if n := countESDedupRows(t, p, tid); n != 0 {
				t.Errorf("%d dedup token rows, want 0", n)
			}
		})
	}
}

// TestTheAppendTokenNamesOneStepAndOneFunction pins the token's derivation: the
// same five fields agree, and changing the step or the function name does not.
func TestTheAppendTokenNamesOneStepAndOneFunction(t *testing.T) {
	tid := uuid.New()
	base := appendToken(tid, "append", "wf", "run", 3)
	if len(base) != 64 {
		t.Fatalf("token length = %d, want 64 hex characters", len(base))
	}
	if again := appendToken(tid, "append", "wf", "run", 3); again != base {
		t.Errorf("the same five fields produced two tokens")
	}
	if other := appendToken(tid, "append", "wf", "run", 4); other == base {
		t.Errorf("a different step produced the same token")
	}
	if other := appendToken(tid, "read", "wf", "run", 3); other == base {
		t.Errorf("a different function name produced the same token")
	}
	if other := appendToken(uuid.New(), "append", "wf", "run", 3); other == base {
		t.Errorf("a different tenant produced the same token")
	}
}

// TestConcurrentDuplicatesOfOneAppendStepAnswerIdentically is requirement
// 4(iv): eight racers over six rounds on one step. Exactly one event lands, all
// eight answers carry the same sequence, and there is one token row.
//
// Six rounds is the argument, not padding: a measured race of this shape was
// caught by one round of eight about 40% of the time and by six rounds ten
// times in ten (cleat#1755).
//
// Mutants: (a) return the duplicate as a plain failure -> a racer's error is
// non-nil, red; (b) drop 2601 from the classifier -> red on SQL Server in CI
// only. The mutant "move the token insert after the event insert" does NOT go
// red (the loser rolls back its event with its token), which is why it is not
// listed here.
func TestConcurrentDuplicatesOfOneAppendStepAnswerIdentically(t *testing.T) {
	const racers = 8
	const rounds = 6
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)

			for round := 0; round < rounds; round++ {
				// A fresh tenant per round: a token is derived from
				// (tenant, function, workflow, run, step), so reusing one would
				// replay the previous round's stored answer.
				tid := uuid.New()
				streamID := "race-" + uuid.NewString()
				ctx := dedupCtx(tid, "wf-race", "run-race", 1)

				var (
					wg    sync.WaitGroup
					mu    sync.Mutex
					seqs  []int64
					errs  []error
					start = make(chan struct{})
				)
				for r := 0; r < racers; r++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						out, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
						mu.Lock()
						defer mu.Unlock()
						if err != nil {
							errs = append(errs, err)
							return
						}
						seqs = append(seqs, out.Sequence)
					}()
				}
				close(start)
				wg.Wait()

				if len(errs) != 0 {
					t.Fatalf("round %d: %d racer(s) errored instead of replaying: %v", round, len(errs), errs)
				}
				for _, s := range seqs {
					if s != seqs[0] {
						t.Fatalf("round %d: racers answered different sequences: %v", round, seqs)
					}
				}
				if n := countESEvents(t, p, tid, streamID); n != 1 {
					t.Errorf("round %d: %d event rows, want 1", round, n)
				}
				if n := countESDedupRows(t, p, tid); n != 1 {
					t.Errorf("round %d: %d dedup token rows, want 1", round, n)
				}
				cleanupESTenant(t, p, tid)
			}
		})
	}
}

// TestAnOversizeAppendRequestWritesNothingAndStoresNoToken pins row 7c's
// append half: a request over the 32 KiB encoded cap is refused BEFORE any
// statement, so nothing is written and no token is stored.
//
// The mutant is to remove the request-size check: the event lands and the
// "zero events" assertion goes red.
func TestAnOversizeAppendRequestWritesNothingAndStoresNoToken(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "oversize-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			// 40,000 'a's: under the 1 MiB MaxEventSize, over the 32 KiB
			// re-marshalled request cap. No HTML-escapable characters, so the
			// wire and re-marshalled sizes agree.
			big := []byte(`"` + strings.Repeat("a", 40000) + `"`)
			_, err := p.append(dedupCtx(tid, "wf-big", "run-big", 1),
				AppendInput{StreamID: streamID, Event: big})
			if err == nil || !strings.Contains(err.Error(), "too_large: re-marshalled request is") {
				t.Fatalf("error = %v, want a too_large: re-marshalled request refusal", err)
			}
			if n := countESEvents(t, p, tid, streamID); n != 0 {
				t.Errorf("%d event rows, want 0 (an oversize request must write nothing)", n)
			}
			if n := countESDedupRows(t, p, tid); n != 0 {
				t.Errorf("%d dedup token rows, want 0", n)
			}
		})
	}
}

// TestAnAppendDoesNotCrossTenants pins row 10 for append. Tenants A and B
// SHARE one stream id, and B's stream and head are seeded FIRST (B has one
// event and head_sequence 1). A appends to that id; B must be untouched.
//
// Seeding the row the policy must exclude, first, is the known-positive: an
// assertion over an empty table passes whatever the policy is.
func TestAnAppendDoesNotCrossTenants(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			// FIXED tenant ids, not uuid.New(): the plan's mutant for this test
			// hard-codes tenant B's UUID into appendOnce's head upsert and
			// insertEvent, which is only expressible if B's id is a constant.
			// They are still distinct and never shared with another test.
			tidA := uuid.MustParse("11111111-1111-4111-8111-111111111111")
			tidB := uuid.MustParse("22222222-2222-4222-8222-222222222222")
			streamID := "shared-append-" + uuid.NewString()
			// The ids are fixed, so clear any rows a KILLED earlier run left
			// behind before seeding; t.Cleanup handles the ordinary paths.
			cleanupESTenant(t, p, tidA)
			cleanupESTenant(t, p, tidB)
			t.Cleanup(func() {
				cleanupESTenant(t, p, tidA)
				cleanupESTenant(t, p, tidB)
			})

			var bSeq int64
			if err := p.appendOnce(tenantCtx(tidB), tidB, streamID, []byte(`{"who":"B"}`), "", &bSeq); err != nil {
				t.Fatalf("seeding tenant B's stream: %v", err)
			}

			out, err := p.append(dedupCtx(tidA, "wf-x", "run-x", 1),
				AppendInput{StreamID: streamID, Event: []byte(`{"who":"A"}`)})
			if err != nil {
				t.Fatalf("tenant A's append: %v", err)
			}
			if out.Sequence != 1 {
				t.Errorf("tenant A's sequence = %d, want 1 (its own stream's head)", out.Sequence)
			}
			if n := countESEvents(t, p, tidB, streamID); n != 1 {
				t.Errorf("tenant B's stream has %d events after A appended, want its own 1", n)
			}
			if got := headSequence(t, p, tidB, streamID); got != 1 {
				t.Errorf("tenant B's head moved to %d; A's append crossed tenants", got)
			}
			if n := countESDedupRows(t, p, tidB); n != 0 {
				t.Errorf("tenant B sees %d dedup token rows, want 0 (A's token is invisible under B)", n)
			}
			if n := countESDedupRows(t, p, tidA); n != 1 {
				t.Errorf("tenant A has %d dedup token rows, want 1", n)
			}
		})
	}
}

// TestAppendRefusesBeforeAnyStatement pins the statement-free refusals. The
// fake refuses Begin, so a refusal that ran after Begin would surface the
// fake's error instead of the plugin's -- which is exactly what the mutant
// "move one check after Begin" turns red.
func TestAppendRefusesBeforeAnyStatement(t *testing.T) {
	tid := uuid.New()
	bigEvent := []byte(`"` + strings.Repeat("a", 40000) + `"`)

	hostCtx := func() context.Context {
		return plugin.WithCallContext(context.Background(), &plugin.CallContext{TenantID: tid.String()})
	}

	cases := []struct {
		name string
		ctx  context.Context
		in   AppendInput
		want string
	}{
		{"no call context at all", context.Background(), AppendInput{StreamID: "s", Event: []byte(`1`)}, "eventstore: append: no tenant context"},
		{"a tenant that is not a UUID", plugin.WithCallContext(context.Background(), &plugin.CallContext{TenantID: "not-a-uuid"}), AppendInput{StreamID: "s", Event: []byte(`1`)}, "is not a UUID"},
		{"an empty stream id", hostCtx(), AppendInput{Event: []byte(`1`)}, "eventstore: append: invalid_input: stream_id is required"},
		{"a 256-byte stream id", hostCtx(), AppendInput{StreamID: strings.Repeat("s", 256), Event: []byte(`1`)}, "eventstore: append: too_long: stream_id is 256 bytes (255 max)"},
		{"an absent event", hostCtx(), AppendInput{StreamID: "s"}, "eventstore: append: invalid_input: event is required"},
		{"a request over 32 KiB", hostCtx(), AppendInput{StreamID: "s", Event: bigEvent}, "eventstore: append: too_large: re-marshalled request is"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, conn := newRefusingPlugin(t)
			_, err := p.append(tc.ctx, tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
			if n := conn.statements(); n != 0 {
				t.Fatalf("%d statement(s) reached the database; the refusal must run first", n)
			}
		})
	}

	// The positive control: a 255-byte stream id and a valid event are
	// accepted by every pre-statement check and reach Begin, where this fake
	// refuses. That refusal is the evidence they got past the checks.
	t.Run("a 255-byte stream id reaches Begin", func(t *testing.T) {
		p, _ := newRefusingPlugin(t)
		_, err := p.append(hostCtx(), AppendInput{StreamID: strings.Repeat("s", 255), Event: []byte(`{"n":1}`)})
		if err == nil || !strings.Contains(err.Error(), "unexpected Begin call") {
			t.Fatalf("error = %v, want the fake driver's Begin refusal (the checks must NOT refuse this)", err)
		}
		for _, prefix := range []string{"invalid_input", "too_long", "too_large"} {
			if strings.Contains(err.Error(), prefix) {
				t.Fatalf("error = %v, want no pre-statement refusal for this case", err)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// A fake that refuses Begin, counting statements
// ---------------------------------------------------------------------------

func newRefusingPlugin(t *testing.T) (*Plugin, *refusingConn) {
	t.Helper()
	conn := &refusingConn{}
	db := sql.OpenDB(refusingConnector{conn: conn})
	t.Cleanup(func() { _ = db.Close() })
	return &Plugin{
		db:      &engine.SQLDBAdapter{DB: db, Dialect: plugin.DialectPostgres},
		dialect: plugin.DialectPostgres,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		config:  Config{MaxEventSize: 1 << 20},
	}, conn
}

type refusingConnector struct{ conn *refusingConn }

func (c refusingConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c refusingConnector) Driver() driver.Driver                        { return refusingDriver{} }

type refusingDriver struct{}

func (refusingDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("refusingDriver: use sql.OpenDB")
}

type refusingConn struct {
	mu    sync.Mutex
	count int
}

func (c *refusingConn) statements() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count
}

func (c *refusingConn) noteStatement() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count++
}

func (c *refusingConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("refusingConn: unexpected Prepare call")
}
func (c *refusingConn) Close() error { return nil }
func (c *refusingConn) Begin() (driver.Tx, error) {
	c.noteStatement()
	return nil, errors.New("unexpected Begin call")
}
func (c *refusingConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	c.noteStatement()
	return nil, errors.New("unexpected Exec call")
}
func (c *refusingConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.noteStatement()
	// The quota check reads one usage row before Begin. Answering it lets the
	// accepted cases reach Begin, which is what the positive control needs;
	// every other query is refused.
	if strings.Contains(q, "FROM event_stream") {
		return &oneUsageRow{}, nil
	}
	return nil, errors.New("unexpected Query call")
}

// oneUsageRow is the (count, bytes) row eventStreamUsage returns.
type oneUsageRow struct{ done bool }

func (*oneUsageRow) Columns() []string { return []string{"count", "bytes"} }
func (*oneUsageRow) Close() error      { return nil }
func (r *oneUsageRow) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0], dest[1] = int64(0), int64(0)
	return nil
}
