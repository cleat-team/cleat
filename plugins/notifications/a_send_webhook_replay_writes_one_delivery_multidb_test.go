package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/plugintest"
)

// capturedLog is a slog.Handler that keeps every record, so a test can say
// which line a call logged and with which attributes.
type capturedLog struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (c *capturedLog) Enabled(context.Context, slog.Level) bool { return true }
func (c *capturedLog) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recs = append(c.recs, r.Clone())
	return nil
}
func (c *capturedLog) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capturedLog) WithGroup(string) slog.Handler      { return c }
func (c *capturedLog) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recs = nil
}

// with returns the records whose message is msg.
func (c *capturedLog) with(msg string) []slog.Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []slog.Record
	for _, r := range c.recs {
		if r.Message == msg {
			out = append(out, r)
		}
	}
	return out
}

func recordAttr(r slog.Record, key string) (slog.Value, bool) {
	var v slog.Value
	var ok bool
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			v, ok = a.Value, true
			return false
		}
		return true
	})
	return v, ok
}

// TestSendWebhookReplayMultiDB is cleat#5300 (review E4), on every dialect the
// suite runs: send_webhook derives its delivery id from (tenant, workflow, run,
// step), so the engine re-executing a call after a crash writes one delivery
// row and hands back the same id, instead of queuing a second delivery of one
// event.
//
// WHAT EACH SUBTEST REACHES, because the lookup that makes a replay idempotent
// runs at three different places and a mutation to one must not hide behind
// another:
//
//   - B: the INSERT raises a duplicate key. An ordinary replay on an ENABLED
//     webhook, and a concurrent twin.
//   - C: the INSERT affects zero rows. A replay after the webhook was DISABLED:
//     the pre-check ignores enabled, the guard's AND enabled leaves nothing to
//     insert, so there is no duplicate key at all.
//   - N: the pre-check says the webhook does not exist. A replay after a SOFT
//     DELETE.
//
// The webhook rows are seeded directly (no secret), through plugin.ForTenant,
// so a second tenant needs no secret store and nothing is left to leak.
func TestSendWebhookReplayMultiDB(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()

			ctx := context.Background()
			dialect := plugin.Dialect(string(be.Dialect))
			logs := &capturedLog{}
			testutil.SetupFullSchema(t, be.DB, be.Dialect)

			p := &Plugin{dialect: dialect, logger: slog.New(logs), httpClient: &http.Client{Timeout: 5 * time.Second}}
			if err := plugin.RunMigrations(ctx, be.DB, dialect, nil,
				[]*plugin.LoadedPlugin{{Plugin: p, Healthy: true}}); err != nil {
				t.Fatalf("migrations: %v", err)
			}
			p.db = &engine.SQLDBAdapter{DB: be.DB, Dialect: dialect}

			// A fixed tenant with letters in it, so upper-casing changes it.
			const tenantA = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
			const tenantB = "bbbbbbbb-aaaa-4ccc-8ddd-eeeeeeeeeeee"
			sweepCtx := plugin.AcrossAllTenants(ctx, "cleat#5300 test: removing the rows the replay test seeded")
			readConn := be.CrossTenantConn(t, ctx, "cleat#5300: webhook_delivery rows around a replay")

			var seeded []uuid.UUID
			defer func() {
				for _, id := range seeded {
					if _, err := p.db.Exec(sweepCtx, `DELETE FROM webhook_delivery WHERE webhook_id = $1`, id); err != nil {
						t.Logf("could not remove deliveries of %s: %v", id, err)
					}
					if _, err := p.db.Exec(sweepCtx, `DELETE FROM webhook_config WHERE id = $1`, id); err != nil {
						t.Logf("could not remove webhook %s: %v", id, err)
					}
				}
			}()
			seedWebhook := func(t *testing.T, tenant string) uuid.UUID {
				t.Helper()
				id := uuid.New()
				now := time.Now()
				if _, err := p.db.Exec(plugin.ForTenant(ctx, uuid.MustParse(tenant)), `
					INSERT INTO webhook_config (tenant_id, id, url, secret_configured, events, enabled, created_at, updated_at)
					VALUES ($1, $2, $3, $4, $5, true, $6, $7)
				`, tenant, id, "https://example.com/replay", true, `["test.event"]`, now, now); err != nil {
					t.Fatalf("seed webhook_config: %v", err)
				}
				seeded = append(seeded, id)
				return id
			}
			setEnabled := func(t *testing.T, tenant string, id uuid.UUID, enabled bool) {
				t.Helper()
				if _, err := p.db.Exec(plugin.ForTenant(ctx, uuid.MustParse(tenant)),
					`UPDATE webhook_config SET enabled = $1 WHERE id = $2`, enabled, id); err != nil {
					t.Fatalf("set enabled=%v: %v", enabled, err)
				}
			}
			softDelete := func(t *testing.T, tenant string, id uuid.UUID) {
				t.Helper()
				if _, err := p.db.Exec(plugin.ForTenant(ctx, uuid.MustParse(tenant)),
					`UPDATE webhook_config SET deleted_at = $1 WHERE id = $2`, time.Now(), id); err != nil {
					t.Fatalf("soft delete: %v", err)
				}
			}
			countFor := func(t *testing.T, webhook uuid.UUID) int {
				t.Helper()
				var n int
				if err := plugintest.QueryRowRebound(t, ctx, readConn, dialect,
					`SELECT count(*) FROM webhook_delivery WHERE webhook_id = $1`, webhook).Scan(&n); err != nil {
					t.Fatalf("count deliveries of %s: %v", webhook, err)
				}
				return n
			}
			countID := func(t *testing.T, id uuid.UUID) int {
				t.Helper()
				var n int
				if err := plugintest.QueryRowRebound(t, ctx, readConn, dialect,
					`SELECT count(*) FROM webhook_delivery WHERE id = $1`, id).Scan(&n); err != nil {
					t.Fatalf("count delivery %s: %v", id, err)
				}
				return n
			}
			// send is one send_webhook call as the engine would make it.
			send := func(cc plugin.CallContext, webhook uuid.UUID, eventType, payload string) (uuid.UUID, error) {
				tenant := uuid.MustParse(cc.TenantID)
				sendCtx := plugin.WithCallContext(auth.WithTenantID(context.Background(), tenant), &cc)
				out, err := p.sendWebhook(sendCtx, fmt.Sprintf(`{"webhook_id":%q,"event_type":%q,"payload":%s}`, webhook, eventType, payload))
				if err != nil {
					return uuid.Nil, err
				}
				var got sendWebhookOutput
				if err := json.Unmarshal([]byte(out), &got); err != nil || got.DeliveryID == uuid.Nil {
					return uuid.Nil, fmt.Errorf("sendWebhook returned %q (%v), want a delivery_id", out, err)
				}
				return got.DeliveryID, nil
			}
			mustSend := func(t *testing.T, cc plugin.CallContext, webhook uuid.UUID) uuid.UUID {
				t.Helper()
				id, err := send(cc, webhook, "test.event", `{"n":1}`)
				if err != nil {
					t.Fatalf("sendWebhook: %v", err)
				}
				return id
			}
			// Every subtest takes its own workflow and run, because the id is
			// derived from them: two subtests sharing a (tenant, workflow, run,
			// step) would, correctly, see each other's rows.
			fresh := func() plugin.CallContext {
				w := "wf-5300-" + uuid.NewString()
				return plugin.CallContext{TenantID: tenantA, WorkflowID: w, RunID: w, Step: 7}
			}

			t.Run("replay_same_step_is_one_row_same_id", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				logs.reset()
				base := fresh()
				first := mustSend(t, base, wh)
				// The replay log line is what scripts/run-integration-hub-scenario.sh
				// greps; the first execution must not emit it.
				if n := len(logs.with(replayLogMessage)); n != 0 {
					t.Fatalf("the first execution logged %q %d time(s)", replayLogMessage, n)
				}
				if n := len(logs.with("notifications: delivery created")); n != 1 {
					t.Fatalf("the first execution logged 'delivery created' %d time(s), want 1", n)
				}
				second := mustSend(t, base, wh)
				if first != second {
					t.Fatalf("replay returned %s, first execution returned %s", second, first)
				}
				if n := countFor(t, wh); n != 1 {
					t.Fatalf("%d delivery rows after a replay, want 1", n)
				}
				recs := logs.with(replayLogMessage)
				if len(recs) != 1 {
					t.Fatalf("the replay logged %q %d time(s), want 1", replayLogMessage, len(recs))
				}
				if v, ok := recordAttr(recs[0], "replay"); !ok || v.Kind() != slog.KindBool || !v.Bool() {
					t.Errorf("the replay line carries replay=%v (present %v), want true", v, ok)
				}
				if n := len(logs.with("notifications: delivery created")); n != 1 {
					t.Errorf("'delivery created' logged %d time(s) in all, want 1 (the replay must not add one)", n)
				}
			})

			// Deliberately NOT compared: the payload. PostgreSQL stores JSONB,
			// which normalises key order and whitespace, and a replay may
			// carry a time-derived payload.
			t.Run("payload_is_not_compared", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				cc := fresh()
				cc.Step = 70
				first, err := send(cc, wh, "test.event", `{"n":1}`)
				if err != nil {
					t.Fatalf("first: %v", err)
				}
				second, err := send(cc, wh, "test.event", `{"n":2,"later":true}`)
				if err != nil {
					t.Fatalf("a replay with a different payload: %v", err)
				}
				if first != second || countFor(t, wh) != 1 {
					t.Fatalf("different payload: ids %s/%s, %d rows; want one id, 1 row", first, second, countFor(t, wh))
				}
			})

			t.Run("different_step_is_two_rows", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				a := fresh()
				b := a
				a.Step, b.Step = 7, 8
				ia, ib := mustSend(t, a, wh), mustSend(t, b, wh)
				if ia == ib || countFor(t, wh) != 2 {
					t.Fatalf("steps 7 and 8: ids %s/%s, %d rows; want two ids, 2 rows", ia, ib, countFor(t, wh))
				}
			})

			t.Run("different_run_is_two_rows", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				a := fresh()
				b := a
				a.RunID, b.RunID = "run-1", "run-2"
				ia, ib := mustSend(t, a, wh), mustSend(t, b, wh)
				if ia == ib || countFor(t, wh) != 2 {
					t.Fatalf("two runs: ids %s/%s, %d rows; want two ids, 2 rows", ia, ib, countFor(t, wh))
				}
			})

			t.Run("different_workflow_is_two_rows", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				// Only the workflow id differs: run, tenant and step are shared.
				a := fresh()
				b := a
				b.WorkflowID = "wf-5300-" + uuid.NewString()
				ia, ib := mustSend(t, a, wh), mustSend(t, b, wh)
				if ia == ib || countFor(t, wh) != 2 {
					t.Fatalf("two workflows: ids %s/%s, %d rows; want two ids, 2 rows", ia, ib, countFor(t, wh))
				}
			})

			t.Run("different_tenant_is_two_rows", func(t *testing.T) {
				whA, whB := seedWebhook(t, tenantA), seedWebhook(t, tenantB)
				a := fresh()
				b := a
				b.TenantID = tenantB
				ia, ib := mustSend(t, a, whA), mustSend(t, b, whB)
				if ia == ib || countFor(t, whA) != 1 || countFor(t, whB) != 1 {
					t.Fatalf("two tenants: ids %s/%s, rows %d/%d; want two ids, one row each", ia, ib, countFor(t, whA), countFor(t, whB))
				}
			})

			t.Run("same_step_different_webhook_is_an_error", func(t *testing.T) {
				whA, whB := seedWebhook(t, tenantA), seedWebhook(t, tenantA)
				cc := fresh()
				cc.Step = 71
				mustSend(t, cc, whA)
				_, err := send(cc, whB, "test.event", `{}`)
				if !errors.Is(err, errDeliveryIDConflict) {
					t.Fatalf("a different webhook at the same step: err = %v, want errDeliveryIDConflict", err)
				}
				if countFor(t, whA) != 1 || countFor(t, whB) != 0 {
					t.Fatalf("rows A=%d B=%d, want 1 and 0: the refused call must write nothing", countFor(t, whA), countFor(t, whB))
				}
			})

			t.Run("same_step_different_event_type_is_an_error", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				cc := fresh()
				cc.Step = 72
				mustSend(t, cc, wh)
				_, err := send(cc, wh, "other.event", `{}`)
				if !errors.Is(err, errDeliveryIDConflict) {
					t.Fatalf("a different event_type at the same step: err = %v, want errDeliveryIDConflict", err)
				}
				if n := countFor(t, wh); n != 1 {
					t.Fatalf("%d rows, want 1", n)
				}
			})

			t.Run("replay_after_disable_returns_the_original_id", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				cc := fresh()
				cc.Step = 73
				first := mustSend(t, cc, wh)
				setEnabled(t, tenantA, wh, false)
				second, err := send(cc, wh, "test.event", `{"n":1}`)
				if err != nil || second != first {
					t.Fatalf("replay after a disable: id %s err %v, want %s and nil", second, err, first)
				}
				// The conflict rule holds on this path too.
				if _, err := send(cc, wh, "other.event", `{}`); !errors.Is(err, errDeliveryIDConflict) {
					t.Errorf("a different event after a disable: err = %v, want errDeliveryIDConflict", err)
				}
				// A step with no delivery is still refused as disabled.
				nextStep := cc
				nextStep.Step = 74
				if _, err := send(nextStep, wh, "test.event", `{}`); err == nil || !strings.Contains(err.Error(), "webhook disabled") {
					t.Errorf("a fresh step on a disabled webhook: err = %v, want 'webhook disabled'", err)
				}
				if n := countFor(t, wh); n != 1 {
					t.Errorf("%d rows, want 1", n)
				}
			})

			t.Run("replay_after_delete_returns_the_original_id", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				cc := fresh()
				cc.Step = 75
				first := mustSend(t, cc, wh)
				softDelete(t, tenantA, wh)
				second, err := send(cc, wh, "test.event", `{"n":1}`)
				if err != nil || second != first {
					t.Fatalf("replay after a delete: id %s err %v, want %s and nil", second, err, first)
				}
				nextStep := cc
				nextStep.Step = 76
				if _, err := send(nextStep, wh, "test.event", `{}`); err == nil || !strings.Contains(err.Error(), "webhook not found") {
					t.Errorf("a fresh step on a deleted webhook: err = %v, want 'webhook not found'", err)
				}
			})

			t.Run("tenant_upper_case_replays", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				cc := fresh()
				cc.Step = 77
				first := mustSend(t, cc, wh)
				upper := cc
				upper.TenantID = strings.ToUpper(tenantA)
				if upper.TenantID == tenantA {
					t.Fatal("the fixture tenant has no letters to upper-case")
				}
				second, err := send(upper, wh, "test.event", `{"n":1}`)
				if err != nil || second != first || countFor(t, wh) != 1 {
					t.Fatalf("upper-case tenant: id %s err %v rows %d, want %s, nil, 1", second, err, countFor(t, wh), first)
				}
			})

			t.Run("empty_run_id_is_two_rows", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				cc := fresh()
				cc.RunID = ""
				ia, ib := mustSend(t, cc, wh), mustSend(t, cc, wh)
				if ia == ib || countFor(t, wh) != 2 {
					t.Fatalf("empty RunID twice: ids %s/%s, %d rows; want two ids, 2 rows", ia, ib, countFor(t, wh))
				}
			})

			t.Run("step_zero_derives", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				cc := fresh()
				cc.Step = 0
				first, second := mustSend(t, cc, wh), mustSend(t, cc, wh)
				if first != second || countFor(t, wh) != 1 {
					t.Fatalf("step 0 twice: ids %s/%s, %d rows; want one id, 1 row", first, second, countFor(t, wh))
				}
			})

			// SIX rounds, not one: a single round of eight racers caught the
			// millisecond-wide window in cleat#1755 about 4 times in 10, and a
			// regression test that catches its own defect 40% of the time reads
			// as coverage. Each round uses a fresh step; a closed channel
			// releases the goroutines together. No sleeps.
			t.Run("concurrent_replay_is_one_row", func(t *testing.T) {
				wh := seedWebhook(t, tenantA)
				const rounds, racers = 6, 8
				for r := 0; r < rounds; r++ {
					cc := fresh()
					cc.Step = 100 + r
					start := make(chan struct{})
					ids := make([]uuid.UUID, racers)
					errs := make([]error, racers)
					var wg sync.WaitGroup
					for i := 0; i < racers; i++ {
						wg.Add(1)
						go func(i int) {
							defer wg.Done()
							<-start
							ids[i], errs[i] = send(cc, wh, "test.event", `{"n":1}`)
						}(i)
					}
					close(start)
					wg.Wait()
					for i := 0; i < racers; i++ {
						if errs[i] != nil {
							t.Fatalf("round %d racer %d: %v", r, i, errs[i])
						}
						if ids[i] != ids[0] {
							t.Fatalf("round %d: racers returned %s and %s for one step", r, ids[0], ids[i])
						}
					}
					if n := countID(t, ids[0]); n != 1 {
						t.Fatalf("round %d: %d rows hold id %s, want 1", r, n, ids[0])
					}
					if n := countFor(t, wh); n != r+1 {
						t.Fatalf("after round %d: %d rows, want %d", r, n, r+1)
					}
				}
			})
		})
	}
}
