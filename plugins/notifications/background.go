package notifications

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// deliveryInterval is how often Run processes due deliveries.
//
// A var rather than a literal so that the test which proves Run marks its own
// loop can drive a real tick. At 30s a test would have to sleep for half a
// minute to see one, so the AcrossAllTenants call below would be covered by no
// test at all -- and it is the one line whose absence breaks the worker
// outright rather than degrading it. cleat#1512.
var deliveryInterval = 30 * time.Second

// webhookAttemptNow is the clock deliver reads for X-Webhook-Timestamp. A var so a test can give
// each sweep a distinct, known value: with the real clock every attempt in one test lands in the
// same second, and "a retry carries a fresh timestamp" could not be told from "computed once". It
// is the worker's wall clock on purpose (see deliver). Tests that replace it restore it with
// t.Cleanup and must not run in parallel with another test that sends a delivery.
var webhookAttemptNow = time.Now

// deliveryHTTPTimeout bounds one outbound delivery POST, response body included
// (http.Client.Timeout covers reading it). It is the client's timeout in Init and
// the number the lease below is derived from.
const deliveryHTTPTimeout = 30 * time.Second

// deliveryLeaseMargin is what a lease allows beyond the HTTP timeout: the secret
// fetch before the POST and the mark* write after it.
const deliveryLeaseMargin = 30 * time.Second

// deliveryLease is how long a claimed delivery stays out of every sweep's due
// set (cleat#3526). It is DERIVED from the HTTP timeout, never a free-standing
// number: if a send could outlast its lease, another sweeper would reclaim the row
// and send it again, which is the defect the claim exists to remove, returning
// through a different path. TestTheLeaseOutlastsTheSlowestSend pins the relation.
const deliveryLease = deliveryHTTPTimeout + deliveryLeaseMargin

// leaseSeconds converts a lease to the whole seconds the claim binds. It refuses
// anything under one second: a zero lease would claim nothing (the row would be
// due again at once), and on MySQL, whose affected-row count is rows CHANGED
// rather than matched, would also make a successful claim read as zero rows.
func leaseSeconds(d time.Duration) (int, error) {
	if d < time.Second {
		return 0, fmt.Errorf("notifications: delivery lease %v is under one second; a lease must outlast the send it protects", d)
	}
	return int(d / time.Second), nil
}

// Run starts the delivery retry loop. It runs every 30 seconds, and also at
// once when send_webhook records a delivery on this process (cleat#3525),
// finding undelivered webhook deliveries whose next_attempt_at <= now() and
// attempting HTTP POST delivery. Returns when ctx is cancelled.
func (p *Plugin) Run(ctx context.Context) error {
	if p.db == nil {
		p.logger.Warn("notifications: no database, delivery loop disabled")
		<-ctx.Done()
		return nil
	}

	// THE DELIVERY LOOP NAMES ITSELF CROSS-TENANT. cleat#1512. webhook_config
	// carries a row-level policy from migration v2, and the policy calls
	// cleat.assert_tenant_set(), which RAISEs rather than filtering when no
	// tenant is in scope. Without this the loop does not degrade -- it fails
	// outright on its first statement after the migration lands.
	//
	// WHICH STATEMENT, precisely, because only one of them needs this and it is
	// not the obvious one. queryDueDeliveries reads webhook_delivery, which has
	// no tenant_id and therefore no policy, so it would run unmarked. It is
	// deliver() that then reads `SELECT url, secret FROM webhook_config WHERE
	// id = $1` -- by delivery, with no tenant predicate of its own, because the
	// delivery row does not know its tenant. That read is what the bypass is
	// for.
	//
	// AcrossAllTenants rather than ForTenant, and the reason is the same fact:
	// there is no tenant to narrow to. The loop cannot know a delivery's tenant
	// until it has read the config, and reading the config is the statement in
	// question. A ForTenant afterwards would buy nothing -- every remaining
	// statement in deliver() writes webhook_delivery, which has no policy.
	//
	// Marked ONCE here rather than at those call sites. The handlers in
	// routes.go are deliberately NOT marked: they run on r.Context(), which
	// carries the request's tenant, and so is the host call in
	// host_functions.go since cleat#1492 bridged the workflow's tenant at the
	// PluginCall boundary. Marking any of them would widen a per-tenant read to
	// every tenant.
	//
	// baseCtx keeps the PRE-bypass context alive. cleat#1992 moved the webhook
	// secret into tenant Secrets, fetched once deliver() has read the config row
	// and therefore knows the tenant -- but engine/plugin_secrets.go refuses
	// every Secrets call, ForTenant's returned methods included, on a ctx that
	// already carries the AcrossAllTenants marker (plugin/crosstenant.go: "a
	// bypass already in scope wins, and this is silent"). The marked ctx below
	// stays in use for webhook_config/webhook_delivery reads and writes, which
	// need it -- webhook_delivery's write grant is scoped to the cleat_sweep
	// role that marking switches to (migration v3). The Secrets.ForTenant call
	// in deliver() must instead build its own per-tenant ctx from baseCtx.
	baseCtx := ctx
	ctx = plugin.AcrossAllTenants(ctx,
		"notifications delivery loop: a due delivery does not know its tenant until its webhook_config row is read")

	ticker := time.NewTicker(deliveryInterval)
	defer ticker.Stop()
	nudge := p.nudgeCh()

	p.logger.Info("notifications: delivery retry loop started", "interval", deliveryInterval)

	for {
		select {
		case <-ctx.Done():
			p.logger.Info("notifications: delivery retry loop stopped")
			return nil

		case <-ticker.C:
		case <-nudge:
		}

		start := time.Now()
		attempted, succeeded, failed, err := p.processDeliveries(ctx, baseCtx)
		if err != nil {
			p.logger.Error("notifications: delivery processing failed",
				"plugin", p.Info().Name,
				"error", err,
			)
			continue
		}
		// A tick that found nothing due is DEBUG: at the 30s interval that is
		// 2,880 lines a day per worker saying nothing, and more at any shorter
		// interval (cleat#3525). A tick that attempted a delivery stays INFO.
		level := slog.LevelInfo
		if attempted == 0 {
			level = slog.LevelDebug
		}
		p.logger.Log(ctx, level, "notifications: work cycle completed",
			"plugin", p.Info().Name,
			"duration_ms", time.Since(start).Milliseconds(),
			"deliveries_attempted", attempted,
			"deliveries_succeeded", succeeded,
			"deliveries_failed", failed,
		)
	}
}

// deliveryRow represents a pending or retrying delivery fetched from the database.
type deliveryRow struct {
	ID           uuid.UUID
	WebhookID    uuid.UUID
	EventType    string
	Payload      json.RawMessage
	AttemptCount int
}

// webhookConfigRow represents the webhook configuration needed for delivery.
// It carries no secret -- cleat#1992 moved that into tenant secrets, keyed
// per-webhook by WebhookSecretName(ID) (routes.go); deliver fetches it
// separately, once it knows this row's tenant.
type webhookConfigRow struct {
	URL              string
	TenantID         uuid.UUID
	SecretConfigured bool
	Enabled          bool
}

// processDeliveries queries for pending and retrying deliveries whose retry
// time has elapsed, and attempts HTTP POST delivery for each.
// Returns (attempted, succeeded, failed, error).
//
// baseCtx is ctx without the AcrossAllTenants marker Run applied -- see the
// comment there. It is passed through unchanged to deliver, which is the
// only place that needs it.
func (p *Plugin) processDeliveries(ctx, baseCtx context.Context) (int, int, int, error) {
	rows, err := p.db.Query(ctx, queryDueDeliveries.For(p.dialect))
	if err != nil {
		return 0, 0, 0, fmt.Errorf("query deliveries: %w", err)
	}
	defer rows.Close()

	var attempted, succeeded, failed int

	for rows.Next() {
		var d deliveryRow
		// plugin.JSONColumn, not &d.Payload directly: SQL Server returns
		// NVARCHAR as a Go string, and database/sql has no fast-path
		// conversion from a string driver.Value into a *json.RawMessage
		// (json.RawMessage is a named []byte type, not the literal []byte
		// database/sql's fast path matches on) -- see JSONColumn's own doc
		// comment for the exact failure signature. lib/pq and
		// go-sql-driver/mysql both return jsonb/json columns as []byte, which
		// convertAssignRows DOES special-case (a []byte value is assignable
		// to any named-[]byte-underlying type), so this scanned successfully
		// on Postgres and MySQL and failed silently -- logged, then
		// `continue`d past -- on every SQL Server row. Found running the real
		// delivery loop against real SQL Server for the first time
		// (cleat-review's requested multi-dialect test on #2198): every due
		// delivery was skipped, attempted stayed 0, and nothing else in this
		// loop's return values said why.
		var payload plugin.JSONColumn
		if err := plugin.ScanRow(rows, &d.ID, &d.WebhookID, &d.EventType, &payload, &d.AttemptCount); err != nil {
			p.logger.Error("notifications: scan delivery row", "error", err)
			continue
		}
		d.Payload = payload.Raw

		// CLAIM BEFORE SENDING (cleat#3526). The due query above is a plain
		// SELECT, and every worker runs this loop, so two sweeps that overlapped
		// could both read this row as due and both POST it -- measured: two POSTs
		// of one delivery on PostgreSQL, MySQL and SQL Server. send_webhook is
		// Idempotent:false. Only the sweep whose UPDATE moves the row's due time
		// goes on to send it; any other, and a delivery cancelled since the read,
		// is skipped.
		claimed, cerr := p.claimDelivery(ctx, d.ID)
		if cerr != nil {
			p.logger.Error("notifications: claim delivery", "delivery_id", d.ID, "error", cerr)
			continue
		}
		if !claimed {
			continue
		}

		attempted++
		// ONE TRACE PER DELIVERY, originated here because a webhook delivery has
		// no caller: this sweep runs on a timer with no inbound request, so there
		// is nothing to continue. cleat#1611.
		//
		// Per DELIVERY rather than per sweep tick, and the loop above is why that
		// is affordable: it iterates deliveries that are DUE, so a quiet period
		// originates nothing at all. Per item rather than per batch because the
		// item is what anyone asks about -- "why did this webhook fail" is a
		// question for a trace; "how long did the sweep take" is one for a metric.
		dctx := plugin.WithNewTrace(ctx)
		outcome, err := p.deliver(dctx, baseCtx, d)
		if err != nil {
			p.logger.Error("notifications: deliver", "delivery_id", d.ID, "error", err)
			continue
		}
		switch outcome {
		case "delivered":
			succeeded++
		case "failed":
			failed++
		}
	}

	return attempted, succeeded, failed, rows.Err()
}

// claimDelivery takes a lease on one due delivery: it moves next_attempt_at
// forward by deliveryLease, and reports true only if this call is the one that
// moved it. It is a compare-and-swap on the row, so it needs no new status, no
// schema change and no change to the mark* guards, and a sweep that dies after
// claiming frees the row when the lease runs out.
//
// THE DATABASE CLOCK ON BOTH SIDES. The SET and the WHERE both use the
// database's own now (nowPlusSecondsSQLExpr, nowSQLExpr), the clock the due query
// and every other next_attempt_at stamp already use. Two workers with skewed
// clocks therefore cannot disagree about whether a lease has run out, and no Go
// time.Time is bound.
//
// The WHERE re-checks status and that the row is still due: a delivery cancelled
// since it was read (handleDeleteWebhook sets 'cancelled'), or claimed by another
// sweep a moment ago, matches nothing. MySQL's affected-row count is rows
// CHANGED; the SET always moves next_attempt_at forward (old <= now < now+lease),
// so changed equals matched provided the lease is at least a second, which
// leaseSeconds enforces.
func (p *Plugin) claimDelivery(ctx context.Context, id uuid.UUID) (bool, error) {
	secs, err := leaseSeconds(deliveryLease)
	if err != nil {
		return false, err
	}
	// $1 is textually first (inside the SET), then $2: MySQL binds by appearance.
	n, err := p.db.Exec(ctx, fmt.Sprintf(`
			UPDATE webhook_delivery
			SET next_attempt_at = %s
			WHERE id = $2 AND status IN ('pending', 'retrying') AND next_attempt_at <= %s
		`, nowPlusSecondsSQLExpr(p.dialect, "$1"), nowSQLExpr(p.dialect)), secs, id)
	if err != nil {
		return false, fmt.Errorf("claim delivery: %w", err)
	}
	return n == 1, nil
}

// deliver attempts a single webhook delivery. It reads the webhook config,
// builds and sends an HTTP POST with HMAC-SHA256 signing, and updates the
// delivery status accordingly. Returns the outcome ("delivered", "retrying", "failed").
//
// baseCtx is the pre-AcrossAllTenants context threaded from Run/processDeliveries
// -- see Run's comment. It is used only to build the per-tenant ctx for the
// Secrets.ForTenant call below; everything else in deliver keeps using ctx,
// which carries the marking that webhook_config/webhook_delivery need.
func (p *Plugin) deliver(ctx, baseCtx context.Context, d deliveryRow) (string, error) {
	// Look up the webhook config.
	//
	// plugin.ScanRow, not a bare .Scan: SQL Server returns UNIQUEIDENTIFIER
	// (tenant_id) in mixed-endian byte order, which uuid.UUID's own Scan
	// takes without error and turns into a DIFFERENT uuid -- see its doc
	// comment. ScanRow substitutes plugin.GUID for any *uuid.UUID
	// destination and swaps it back, the same correction routes.go's own
	// scans in this package already get.
	// deleted_at IS NULL: defense-in-depth on top of queryDueDeliveries' own
	// join guard below and handleDeleteWebhook's proactive cancellation
	// (routes.go) -- cleat#2220, the same belt-and-suspenders shape cleat#2199
	// gave webhookingest's deliver-path lookups. This is the layer that
	// matters if either of those has a bug or a race admits a delivery for a
	// webhook that has since been soft-deleted.
	var cfg webhookConfigRow
	err := plugin.ScanRow(p.db.QueryRow(ctx, `
			SELECT url, tenant_id, secret_configured, enabled FROM webhook_config WHERE id = $1 AND deleted_at IS NULL
		`, d.WebhookID), &cfg.URL, &cfg.TenantID, &cfg.SecretConfigured, &cfg.Enabled)
	if err != nil {
		return "", fmt.Errorf("lookup webhook config: %w", err)
	}
	// A DISABLED webhook's deliveries are HELD (cleat#3539): not sent, and not
	// touched, so that re-enabling resumes them. queryDueDeliveries' join already
	// leaves them out, and that is the layer that matters; this is the one for a
	// disable that lands between the sweep's read and this lookup, the way the
	// deleted_at filter above is for a delete.
	//
	// IT IS NOT HOW A HELD ROW IS KEPT OUT OF THE SWEEP. A row skipped here would
	// still be in queryDueDeliveries' result, which is ORDER BY next_attempt_at
	// LIMIT 100 across every webhook, so held rows left in it would take places
	// ahead of enabled webhooks' deliveries. Nothing is marked: the claim moved
	// next_attempt_at by the lease, so a re-enable inside that minute resumes the
	// row up to a lease later, and the join excludes it from the next sweep.
	if !cfg.Enabled {
		return "held", nil
	}

	// A signing secret is now REQUIRED on every webhook (cleat#1992/#2172,
	// owner decision (b)): handleCreateWebhook refuses to create one without
	// it and handleUpdateWebhook refuses to clear it, so secret_configured
	// unset is refused here rather than read as "sign with an empty key" --
	// there is no path today that produces such a row, but this is what
	// makes that a failed delivery instead of an unsigned one if it is ever
	// reached. The secret MUST be readable: Secrets.ForTenant, not the
	// request-path Get, since this sweep has no request to inherit a tenant
	// from and cfg.TenantID is what it just read above -- declared in
	// plugin/a_secrets_for_tenant_is_declared_test.go's secretsForTenantLedger.
	// ANY lookup failure here fails the delivery attempt outright rather than
	// falling back to an empty-key signature nobody configured -- the same
	// "a lookup failure must not read as unsigned" reasoning cleat#2172 needed
	// for webhookingest's inbound verification, applied to this plugin's
	// outbound one.
	//
	// Both failure paths below go through retryOrFail rather than a bare
	// error return. Before cleat-review on #2198, deliver() returned an error
	// here and processDeliveries just `continue`d: the delivery row was never
	// touched, so it stayed pending forever, was retried every tick with
	// nothing but a log line to show for it, got no attempt_count, and
	// GET .../deliveries had no way to say why. A retired or undecryptable
	// secret is not a transient condition that will clear on the next tick
	// the way a network blip might, but it is still recorded through the
	// same retry-then-fail machinery as every other delivery error, so it
	// surfaces in the same place an operator already looks.
	if !cfg.SecretConfigured {
		return p.retryOrFail(ctx, d, fmt.Sprintf("webhook %s has no secret configured", d.WebhookID))
	}
	tenantCtx := plugin.ForTenant(baseCtx, cfg.TenantID)
	secret, err := p.secrets.ForTenant(cfg.TenantID.String()).Get(tenantCtx, WebhookSecretName(d.WebhookID))
	if err != nil {
		return p.retryOrFail(ctx, d, fmt.Sprintf("get webhook secret: %v", err))
	}

	// Build the request body.
	payloadBytes := []byte(d.Payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payloadBytes)
	signature := hex.EncodeToString(mac.Sum(nil))

	// V2 also signs the time of THIS attempt (clew#1356 F-4), so a receiver can
	// refuse a captured delivery replayed later. deliver runs once per HTTP
	// attempt -- the first send, every retry and every redelivery -- so reading
	// the clock here gives each attempt its own timestamp over the same body.
	// The worker's wall clock on purpose, not the database clock: the receiver
	// compares the header with its own wall clock, and the request leaves from
	// this process.
	ts := strconv.FormatInt(webhookAttemptNow().Unix(), 10)
	macV2 := hmac.New(sha256.New, []byte(secret))
	macV2.Write([]byte(ts))
	macV2.Write([]byte("."))
	macV2.Write(payloadBytes)
	signatureV2 := hex.EncodeToString(macV2.Sum(nil))

	req, err := http.NewRequestWithContext(ctx, "POST", cfg.URL, bytes.NewReader(payloadBytes))
	if err != nil {
		return "", fmt.Errorf("create request: %w", err)
	}
	plugin.SetTraceparentFromContext(ctx, req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Event", d.EventType)
	req.Header.Set("X-Webhook-Signature", "sha256="+signature)
	// Additive: V1 above is unchanged, so a receiver that verifies it keeps working. V2 is the HMAC
	// of "<X-Webhook-Timestamp>.<body>" and is what a receiver verifies, with a freshness window, to
	// refuse a replay.
	req.Header.Set("X-Webhook-Timestamp", ts)
	req.Header.Set("X-Webhook-Signature-V2", "sha256="+signatureV2)
	// The delivery's own id, the webhook_delivery.id the list route returns: the same value on the
	// first send, on every retry and after a redelivery (cleat#3612), because all of them are this
	// row. A receiver dedupes on it and an operator matches a receiver's log line to a delivery.
	// Not covered by either signature: V1 is the HMAC of the body alone (cleat#3621), V2 of the
	// timestamp and the body.
	req.Header.Set("X-Webhook-Delivery", d.ID.String())

	// Execute the HTTP request.
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return p.retryOrFail(ctx, d, fmt.Sprintf("request failed: %v", err))
	}
	defer resp.Body.Close()

	respBodyBytes, _ := io.ReadAll(resp.Body)
	respBody := string(respBodyBytes)

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return "delivered", p.markDelivered(ctx, d.ID, d.AttemptCount+1, resp.StatusCode, respBody)
	}

	reason := fmt.Sprintf("HTTP %d: %s", resp.StatusCode, respBody)
	if isPermanentWebhookRefusal(resp.StatusCode) {
		// The receiver said, in a form HTTP defines, that THIS request will never be accepted.
		// Retrying it for another ~6h21m only repeats the refusal (cleat#3611).
		return "failed", p.markFailed(ctx, d.ID, d.AttemptCount+1, reason)
	}
	return p.retryOrFail(ctx, d, reason)
}

// isPermanentWebhookRefusal reports whether a receiver's non-2xx status is a refusal of the event
// itself, which no repeat can change: 410 (the endpoint is gone), 413 (it is too large) and 422
// (it cannot be processed).
//
// Every OTHER status stays retryable, 4xx included, and that is deliberate rather than an
// omission. 401, 403 and 404 are what a receiver answers while its credentials, its allow-list or
// its route are wrong or not yet deployed, all of which an operator repairs from the outside; 408,
// 425 and 429 are explicitly "try again"; every 5xx is the receiver's own fault. 400 was left out
// on a review of cleat#3616 and the coordinator's decision of 2026-10-30: receivers commonly answer
// 400 for a failed signature check, which a rotated secret repairs from the outside, so it is the
// same case as 401. There is no way to resend a delivery once it is `failed` (cleat#3612), so
// classifying one of those as permanent would turn a repairable outage into lost events. With a
// redeliver route more codes could move here, 400 first.
func isPermanentWebhookRefusal(status int) bool {
	switch status {
	case http.StatusGone, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// retryOrFail marks a delivery for another attempt, or permanently failed
// once it has reached the retry ceiling, and returns the outcome in the same
// (string, error) shape markRetrying/markFailed's callers already expect.
// Shared by every failure path in deliver -- a network error, a non-2xx
// response, and (cleat#1992/#2172, cleat-review on #2198) a secret that could
// not be configured or read -- so each is recorded the same way instead of
// some going through markRetrying/markFailed and others returning a bare
// error that processDeliveries only logs and drops.
func (p *Plugin) retryOrFail(ctx context.Context, d deliveryRow, reason string) (string, error) {
	newCount := d.AttemptCount + 1
	if newCount >= 10 {
		return "failed", p.markFailed(ctx, d.ID, newCount, reason)
	}
	return "retrying", p.markRetrying(ctx, d.ID, newCount, reason)
}

// markDelivered updates the delivery as successfully delivered.
func (p *Plugin) markDelivered(ctx context.Context, id uuid.UUID, attemptCount, statusCode int, responseBody string) error {
	// AND status IN ('pending', 'retrying'): a delivery attempt in flight
	// races handleDeleteWebhook's own cancellation (routes.go) exactly the
	// way sendWebhook's guarded INSERT races the same delete
	// (host_functions.go) -- cleat-review's #2233 finding. Without this, an
	// attempt that was already under way when the delete committed the
	// row's status to 'cancelled' would overwrite that back to 'delivered'
	// afterward, resurrecting a delivery the tenant asked to stop.
	_, err := p.db.Exec(ctx, `
			UPDATE webhook_delivery
			SET status = 'delivered',
			    attempt_count = $1,
			    last_attempt_at = now(),
			    delivered_at = now(),
			    response_code = $2,
			    response_body = $3
			WHERE id = $4 AND status IN ('pending', 'retrying')
		`, attemptCount, statusCode, responseBody, id)
	if err != nil {
		return fmt.Errorf("mark delivered: %w", err)
	}
	p.logger.Info("notifications: delivery delivered", "id", id, "attempts", attemptCount)
	return nil
}

// markRetrying updates the delivery for retry with exponential backoff.
//
// The backoff is added IN SQL, against the DATABASE's clock -- see
// nowSQLExpr/nowPlusSecondsSQLExpr's doc comment below. Go computes only the
// backoff DURATION (nextBackoff); the resulting instant is the database
// server's own "now" plus that many seconds, never the app's.
func (p *Plugin) markRetrying(ctx context.Context, id uuid.UUID, attemptCount int, reason string) error {
	backoffSeconds := int(nextBackoff(attemptCount).Seconds())
	// Every placeholder numbered once, strictly increasing in the order it
	// appears in the text -- $2 (backoffSeconds) is used inside the
	// next_attempt_at expression, ahead of $3/$4 textually, so the args
	// below are ordered to match rather than to match the column order in
	// the SET list. See CLAUDE.md's "MySQL binds `?` by APPEARANCE".
	// AND status IN ('pending', 'retrying'): see markDelivered's comment --
	// the same guard against resurrecting a delivery a concurrent delete
	// already cancelled.
	query := fmt.Sprintf(`
			UPDATE webhook_delivery
			SET status = 'retrying',
			    attempt_count = $1,
			    last_attempt_at = %s,
			    next_attempt_at = %s,
			    response_body = $3
			WHERE id = $4 AND status IN ('pending', 'retrying')
		`, nowSQLExpr(p.dialect), nowPlusSecondsSQLExpr(p.dialect, "$2"))
	_, err := p.db.Exec(ctx, query, attemptCount, backoffSeconds, reason, id)
	if err != nil {
		return fmt.Errorf("mark retrying: %w", err)
	}
	p.logger.Info("notifications: delivery retrying",
		"id", id, "attempt", attemptCount, "next_attempt_seconds", backoffSeconds, "reason", reason)
	return nil
}

// markFailed updates the delivery as permanently failed.
func (p *Plugin) markFailed(ctx context.Context, id uuid.UUID, attemptCount int, reason string) error {
	// AND status IN ('pending', 'retrying'): see markDelivered's comment --
	// the same guard against resurrecting a delivery a concurrent delete
	// already cancelled.
	_, err := p.db.Exec(ctx, `
			UPDATE webhook_delivery
			SET status = 'failed',
			    attempt_count = $1,
			    last_attempt_at = now(),
			    response_body = $2
			WHERE id = $3 AND status IN ('pending', 'retrying')
		`, attemptCount, reason, id)
	if err != nil {
		return fmt.Errorf("mark failed: %w", err)
	}
	p.logger.Warn("notifications: delivery failed", "id", id, "attempts", attemptCount, "reason", reason)
	return nil
}

// nextBackoff returns the delay before the next retry based on the attempt
// count. The backoff schedule is: 1m, 5m, 15m, then 1h for subsequent retries.
func nextBackoff(attemptCount int) time.Duration {
	switch attemptCount {
	case 1:
		return 1 * time.Minute
	case 2:
		return 5 * time.Minute
	case 3:
		return 15 * time.Minute
	default:
		return 1 * time.Hour
	}
}

// nowSQLExpr returns a dialect-correct SQL expression for "the database's
// own now" -- used to stamp next_attempt_at (in sendWebhook and markRetrying)
// out of the SAME clock queryDueDeliveries (below) compares it against: the
// database server's, not the Go process's.
//
// A gap found in cleat-review's re-check of #2198: sendWebhook and
// markRetrying used to stamp next_attempt_at with Go's time.Now() (the
// app/host clock). Measured: MySQL runs about 35ms behind the Go host clock
// in cleat-review's environment, so a freshly-created delivery's
// next_attempt_at (host clock, "now") read as still in the future against
// the database's own, slightly earlier "now" -- it missed its first sweep
// every time. Any app/DB clock skew, in EITHER direction, delays every
// attempt -- creation and every retry -- by the same amount, silently.
// Stamping with the database's own clock, exactly as queryDueDeliveries's
// own read side already does, removes the skew rather than bounding it.
func nowSQLExpr(d plugin.Dialect) string {
	switch d {
	case plugin.DialectMySQL:
		return "NOW(6)"
	case plugin.DialectMSSQL:
		return "SYSUTCDATETIME()"
	default:
		return "now()"
	}
}

// nowPlusSecondsSQLExpr returns a dialect-correct SQL expression for "the
// database's own now, advanced by the number of seconds bound at ph" -- the
// same shape as engine's internal Dialect.intervalExpr
// (engine/query_builder.go), reproduced here because a plugin cannot import
// engine (see plugin.Secrets' own doc comment for why): PostgreSQL's
// interval literal multiplied by a bound count, MySQL's INTERVAL clause
// with the count unquoted and singular, and SQL Server's DATEADD in place
// of an interval type it does not have.
func nowPlusSecondsSQLExpr(d plugin.Dialect, ph string) string {
	switch d {
	case plugin.DialectMySQL:
		return fmt.Sprintf("NOW(6) + INTERVAL %s SECOND", ph)
	case plugin.DialectMSSQL:
		return fmt.Sprintf("DATEADD(SECOND, %s, SYSUTCDATETIME())", ph)
	default:
		return fmt.Sprintf("now() + interval '1 second' * %s", ph)
	}
}

// Deliveries that are due: pending or retrying, with their next attempt in the
// past.
//
// `LIMIT 100` has no T-SQL spelling (cleat#1133). `now()` does not either, but
// that one the adapter handles -- plugin.Rebind rewrites it to
// SYSUTCDATETIME(), so only the row limit needs an arm. The split is the same
// one the adapter draws everywhere: a token that maps one-to-one is rewritten
// centrally; a construct that moves to a different clause is written out.
//
// THE MYSQL ARM USES `NOW(6)`, NOT A BARE `now()`. next_attempt_at is
// TIMESTAMP(6) (migrations.go), storing microseconds -- at the time this was
// found, the value sendWebhook inserted was Go's time.Now(), full precision.
// (sendWebhook and markRetrying now stamp next_attempt_at with the
// database's own clock too -- see nowSQLExpr above, added for a related but
// distinct bug -- so this paragraph's "the value sendWebhook inserts" is
// history rather than current behaviour; the precision mismatch it explains
// would have applied to an app-clock value just the same.) MySQL's `now()`
// with no argument returns SECOND precision, truncating any fractional part
// to zero.
// So `next_attempt_at <= now()` compares a microsecond-precise value against
// one truncated DOWN to the start of the current second: a delivery whose
// next_attempt_at falls anywhere after that second's :00 -- which is nearly
// always, since it is set to "now" at creation -- reads as still in the
// future until the wall clock ticks over to the NEXT second. Found running
// this against real MySQL with no delay between creating a delivery and
// sweeping for it (cleat-review on #2198's requested test): attempted=0 on
// every run, despite the row existing with status='pending' and
// next_attempt_at a few milliseconds in the past. NOW(6) matches the
// column's own precision, the same fix engine/query_builder.go's nowExpr()
// already uses for MySQL. In production, where Run ticks every
// deliveryInterval (30s) rather than immediately, this cost at most one
// missed sweep before the next one caught it -- silent by dilution, not by
// impossibility, which is exactly the class of bug a lower-frequency
// production system does not surface for itself.
// AND wc.enabled (cleat#3539) is what HOLDS the deliveries of a disabled webhook:
// they stay pending/retrying and unchanged, and are due again the moment the
// webhook is re-enabled. It belongs in this join and nowhere later: the query is
// ORDER BY next_attempt_at LIMIT 100 over every webhook, so a held row left in the
// result and skipped afterwards would still take one of the 100. The claim's lease
// (two sweep intervals) takes a skipped row out of the next sweep, so that delays
// an enabled webhook's delivery by a sweep or two while fewer than about 200 rows
// are held, and starves it for as long as more are.
//
// INNER JOIN webhook_config, not a LEFT JOIN: cleat#2220. A LEFT JOIN plus
// "wc.deleted_at IS NULL" would read true when there is no matching config
// row at all (a missing row makes every wc.* column NULL, and NULL IS NULL
// is true in SQL) -- admitting a delivery whose webhook was hard-deleted as
// though it were merely "not soft-deleted". That case is reachable here in a
// way it was not for webhookingest's LEFT JOIN (background.go there): this
// plugin's webhook_config row IS hard-deleted, by admin.drop_tenant, and
// migrations.go v7's ON DELETE CASCADE removes the matching webhook_delivery
// rows at the same time -- so in steady state a delivery with no matching
// config should not exist, and an INNER JOIN says so rather than silently
// admitting it if that invariant is ever violated.
var queryDueDeliveries = plugin.Query{
	Default: `SELECT d.id, d.webhook_id, d.event_type, d.payload, d.attempt_count
FROM webhook_delivery d
JOIN webhook_config wc ON wc.id = d.webhook_id AND wc.deleted_at IS NULL AND wc.enabled
WHERE d.status IN ('pending', 'retrying')
  AND d.next_attempt_at <= now()
ORDER BY d.next_attempt_at ASC
LIMIT 100`,
	MySQL: `SELECT d.id, d.webhook_id, d.event_type, d.payload, d.attempt_count
FROM webhook_delivery d
JOIN webhook_config wc ON wc.id = d.webhook_id AND wc.deleted_at IS NULL AND wc.enabled = 1
WHERE d.status IN ('pending', 'retrying')
  AND d.next_attempt_at <= NOW(6)
ORDER BY d.next_attempt_at ASC
LIMIT 100`,
	MSSQL: `SELECT TOP 100 d.id, d.webhook_id, d.event_type, d.payload, d.attempt_count
FROM webhook_delivery d
JOIN webhook_config wc ON wc.id = d.webhook_id AND wc.deleted_at IS NULL AND wc.enabled = 1
WHERE d.status IN ('pending', 'retrying')
  AND d.next_attempt_at <= now()
ORDER BY d.next_attempt_at ASC`,
}

// nudgeCh returns the channel send_webhook uses to wake Run, building it on
// first use. Buffered by one: any number of deliveries recorded while a sweep
// is running collapse into a single follow-up sweep, which is all they need.
func (p *Plugin) nudgeCh() chan struct{} {
	p.nudgeOnce.Do(func() { p.nudge = make(chan struct{}, 1) })
	return p.nudge
}

// nudgeDeliveryLoop asks this process's Run to sweep now rather than at its next
// tick. It never blocks and never fails: with no loop running, or one already
// signalled, the signal is dropped and the delivery waits for the tick exactly
// as it did before (cleat#3525).
func (p *Plugin) nudgeDeliveryLoop() {
	select {
	case p.nudgeCh() <- struct{}{}:
	default:
	}
}
