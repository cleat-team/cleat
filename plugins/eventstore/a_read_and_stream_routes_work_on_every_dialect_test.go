// TestReadAndStreamRoutesWorkOnEveryDialect pins cleat#2257: handleRead and
// handleSSE both scanned the event column into a bare json.RawMessage.
// json.RawMessage is a named []byte type, and database/sql's convertAssign
// fast path does not convert a driver string into one -- go-mssqldb returns
// NVARCHAR as string, so every row failed to scan on SQL Server. handleRead
// logged the error and skipped the row, returning an empty list; handleSSE
// did the same inside its poll loop, so a stream client on SQL Server never
// received an event at all. Found during #2257's sweep for the same bug
// shape #2206 fixed elsewhere in this tree; fixed the same way, via
// plugin.JSONColumn.
package eventstore

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

func TestReadAndStreamRoutesWorkOnEveryDialect(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()

			ctx := context.Background()
			dialect := plugin.Dialect(string(be.Dialect))

			testutil.SetupFullSchema(t, be.DB, be.Dialect)

			p := &Plugin{dialect: dialect, logger: slog.Default(), config: Config{MaxEventSize: 1 << 20}}
			if err := plugin.RunMigrations(ctx, be.DB, dialect, nil,
				[]*plugin.LoadedPlugin{{Plugin: p, Healthy: true}}); err != nil {
				t.Fatalf("migrations: %v", err)
			}
			p.db = &engine.SQLDBAdapter{DB: be.DB, Dialect: dialect}

			tenantID := uuid.MustParse(engine.DefaultTenantUUID)
			tenantCtx := auth.WithTenantID(context.Background(), tenantID)

			streamID := "read-test-" + uuid.New().String()
			eventBody := `{"n":1}`

			// Through the real route: handleAppend used to 500 on MySQL here
			// (cleat#2260, fixed by this PR) -- "You can't specify target
			// table 'event_stream' for update in FROM clause" (error 1093),
			// from its old MAX(sequence) subquery reading the same table it
			// inserted into, which MySQL disallows. Postgres/MSSQL have no
			// such restriction, which is presumably why it shipped.
			appendTestEvent(t, tenantCtx, p, be.Name, streamID, eventBody)

			// handleRead, through the real route. cleat#2257's sweep found
			// this returning an empty list on SQL Server -- unrelated to
			// the append succeeding above.
			readReq := httptest.NewRequest("GET", "/events/"+streamID, nil).WithContext(tenantCtx)
			readReq.SetPathValue("stream_id", streamID)
			readRec := httptest.NewRecorder()
			p.handleRead(readRec, readReq)
			if readRec.Code != http.StatusOK {
				t.Fatalf("read: want 200, got %d: %s", readRec.Code, readRec.Body.String())
			}

			var events []struct {
				Sequence int64           `json:"sequence"`
				Event    json.RawMessage `json:"event"`
			}
			if err := json.Unmarshal(readRec.Body.Bytes(), &events); err != nil {
				t.Fatalf("decode read response: %v", err)
			}
			if len(events) != 1 {
				t.Fatalf("handleRead on %s: got %d events, want 1 -- this is exactly the scan "+
					"this test pins", be.Name, len(events))
			}
			assertSameJSON(t, be.Name, "handleRead", events[0].Event, eventBody)

			// handleSSE, through the real route. Same bug shape, in the poll
			// loop's own scan. The handler blocks on a context and polls
			// once a second. handleSSE only streams events after the
			// sequence it saw at start, so this leg waits on two conditions,
			// each bounded by sseConditionBound as a FAILURE timeout only:
			//
			//  1. the handler's initial "current sequence" query has been
			//     scanned (an append that lands before that scan becomes the
			//     starting sequence and is never streamed), then it appends
			//     a SECOND event;
			//  2. that second event's data line appears in the SSE output.
			//
			// This leg used to sleep 200 ms for the first and read after a
			// fixed 2.5 s window for the second; a loaded runner outlasted
			// both (cleat#4050: the append landed 3 s in, the body was "").
			probe := &initialSeqProbe{PluginDB: p.db, read: make(chan struct{})}
			p.db = probe

			sseCtx, cancel := context.WithCancel(tenantCtx)
			sseReq := httptest.NewRequest("GET", "/events/"+streamID+"/stream", nil).WithContext(sseCtx)
			sseReq.SetPathValue("stream_id", streamID)
			sseRec := newLockedRecorder()

			done := make(chan struct{})
			go func() {
				defer close(done)
				p.handleSSE(sseRec, sseReq)
			}()
			// Stop the handler and wait for it on every exit path, a Fatalf
			// included, so it never outlives the DB that be.Cleanup closes.
			defer func() {
				cancel()
				select {
				case <-done:
				case <-time.After(sseHandlerExitBound):
					t.Errorf("handleSSE on %s did not return within %s of its context being cancelled",
						be.Name, sseHandlerExitBound)
				}
			}()

			// Condition 1: the initial sequence query has been scanned.
			w1 := time.NewTimer(sseConditionBound)
			defer w1.Stop()
			select {
			case <-probe.read:
				if probe.err != nil {
					t.Fatalf("handleSSE on %s: its initial sequence query failed: %v; body: %q",
						be.Name, probe.err, sseRec.String())
				}
			case <-done:
				// A failed initial scan makes handleSSE return at once, so
				// probe.read and done can both be ready and select picks at
				// random. Look at the probe first so the SQL error is named.
				select {
				case <-probe.read:
					if probe.err != nil {
						t.Fatalf("handleSSE on %s: its initial sequence query failed: %v; body: %q",
							be.Name, probe.err, sseRec.String())
					}
				default:
				}
				t.Fatalf("handleSSE on %s returned before its initial sequence query completed; body: %q",
					be.Name, sseRec.String())
			case <-w1.C:
				t.Fatalf("handleSSE on %s: waited %s for its initial sequence query "+
					"(SELECT COALESCE(MAX(sequence), 0)) to complete; body so far: %q",
					be.Name, sseConditionBound, sseRec.String())
			}

			secondBody := `{"n":2}`
			appendTestEvent(t, tenantCtx, p, be.Name, streamID, secondBody)

			// Condition 2: the second event's data line has been streamed.
			w2 := time.NewTimer(sseConditionBound)
			defer w2.Stop()
			var line string
		waitData:
			for {
				if l, ok := findSSEDataLine(sseRec.String(), "sequence"); ok {
					line = l
					break waitData
				}
				select {
				case <-sseRec.wrote:
				case <-done:
					// Safety net, not a live case today: while sseCtx is not
					// cancelled handleSSE's poll loop returns only on
					// ctx.Done(). It is kept so a handler that starts
					// returning early fails with a named message instead of
					// waiting out the bound. A write may have landed just
					// before the return, so look once more.
					if l, ok := findSSEDataLine(sseRec.String(), "sequence"); ok {
						line = l
						break waitData
					}
					t.Fatalf("handleSSE on %s returned before streaming the second event's data line; received body: %q",
						be.Name, sseRec.String())
				case <-w2.C:
					t.Fatalf("handleSSE on %s: waited %s for the SSE data line of the second event "+
						"(appended after its initial sequence query was scanned); received body: %q",
						be.Name, sseConditionBound, sseRec.String())
				}
			}
			var msg struct {
				Sequence int64           `json:"sequence"`
				Event    json.RawMessage `json:"event"`
			}
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				t.Fatalf("handleSSE on %s: decode SSE payload %q: %v", be.Name, line, err)
			}
			assertSameJSON(t, be.Name, "handleSSE", msg.Event, secondBody)
		})
	}
}

// findSSEDataLine returns the payload of the first "data: " line in an SSE
// body that decodes as JSON containing the given key.
func findSSEDataLine(body, key string) (string, bool) {
	for _, line := range strings.Split(body, "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		if strings.Contains(payload, `"`+key+`"`) {
			return payload, true
		}
	}
	return "", false
}

// assertSameJSON compares parsed JSON structure, not raw bytes: Postgres's
// jsonb column re-serializes on the way back out (a space after ":"), which
// is real, harmless reformatting -- not the bug either test above pins.
func assertSameJSON(t *testing.T, dialectName, route string, got json.RawMessage, want string) {
	t.Helper()
	var gotParsed, wantParsed any
	if err := json.Unmarshal(got, &gotParsed); err != nil {
		t.Fatalf("%s on %s: event %q is not valid JSON: %v", route, dialectName, got, err)
	}
	if err := json.Unmarshal([]byte(want), &wantParsed); err != nil {
		t.Fatalf("invalid want JSON: %v", err)
	}
	if !jsonEqual(gotParsed, wantParsed) {
		t.Errorf("%s on %s: event = %s, want %s", route, dialectName, got, want)
	}
}

func jsonEqual(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

// appendTestEvent appends one event through the real handleAppend route.
func appendTestEvent(t *testing.T, tenantCtx context.Context, p *Plugin, backendName, streamID, event string) {
	t.Helper()
	req := httptest.NewRequest("POST", "/events/"+streamID, strings.NewReader(event)).WithContext(tenantCtx)
	req.SetPathValue("stream_id", streamID)
	rec := httptest.NewRecorder()
	p.handleAppend(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("append on %s: want 201, got %d: %s", backendName, rec.Code, rec.Body.String())
	}
}

// sseConditionBound is the FAILURE timeout for each condition the handleSSE
// leg waits on. It is never a success-path delay: each wait returns the
// moment its condition holds. cleat#4050 came from a fixed 2.5 s window that
// a loaded runner outlasted (an append landing 3 s in).
const sseConditionBound = 30 * time.Second

// sseHandlerExitBound bounds a DIFFERENT condition: handleSSE returning after
// its context is cancelled. It is a separate constant so that a change to
// sseConditionBound does not also produce a spurious "did not return" error
// beside the message under test.
const sseHandlerExitBound = 10 * time.Second

// lockedRecorder is an http.ResponseWriter and http.Flusher that the test can
// read WHILE handleSSE writes it. httptest.ResponseRecorder is not safe for
// that, and the previous version of this test only read it after the handler
// had returned. WriteHeader and Flush write no body bytes, so String() holds
// only the SSE data frames.
type lockedRecorder struct {
	mu     sync.Mutex
	header http.Header // touched only by the handler goroutine
	code   int
	body   bytes.Buffer
	wrote  chan struct{} // capacity 1, poked (never blocking) after every Write
}

func newLockedRecorder() *lockedRecorder {
	return &lockedRecorder{header: make(http.Header), wrote: make(chan struct{}, 1)}
}

func (r *lockedRecorder) Header() http.Header { return r.header }

func (r *lockedRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.code = code
}

func (r *lockedRecorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	n, err := r.body.Write(b)
	r.mu.Unlock()
	select {
	case r.wrote <- struct{}{}:
	default:
	}
	return n, err
}

// Flush is a no-op; it exists so handleSSE's w.(http.Flusher) check passes.
func (r *lockedRecorder) Flush() {}

func (r *lockedRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

// initialSeqProbe wraps the plugin's PluginDB and closes `read` once
// handleSSE's initial "current sequence" QueryRow has been SCANNED. That is
// the precondition for the second append: an append that lands before the
// scan becomes lastSeq and is never streamed. The SSE body cannot signal it,
// because the handler writes nothing between that query and its first event.
type initialSeqProbe struct {
	plugin.PluginDB
	once sync.Once
	read chan struct{}
	err  error // the Scan's error; written before read is closed
}

func (p *initialSeqProbe) QueryRow(ctx context.Context, query string, args ...any) plugin.RowScanner {
	row := p.PluginDB.QueryRow(ctx, query, args...)
	if !strings.Contains(query, "MAX(sequence)") {
		return row
	}
	return probedRow{inner: row, probe: p}
}

type probedRow struct {
	inner plugin.RowScanner
	probe *initialSeqProbe
}

func (r probedRow) Scan(dest ...any) error {
	err := r.inner.Scan(dest...)
	r.probe.once.Do(func() {
		r.probe.err = err
		close(r.probe.read)
	})
	return err
}
