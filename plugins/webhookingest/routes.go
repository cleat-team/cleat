package webhookingest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/eventtriggers"
	"github.com/google/uuid"
)

// defaultWebhookEventType is the event_type handleIngestWebhook assigns when
// neither X-Github-Event nor X-Event-Type is present. awaitWebhook
// (host_functions.go) defaults an unset AwaitWebhookInput.EventType to the
// same value, so a caller matching order-lifecycle's shape (no custom
// header sent, EventType left unset on the await call) keeps working
// unchanged under the correlated claim -- the claim is keyed on an EXACT
// event_type (eventtriggers.queryOldestUnprocessedEventForClaim), so the
// two sides have to agree on a default rather than each independently
// treating "unset" as "no filter", which is what the old two-step poll did.
const defaultWebhookEventType = "webhook"

func (p *Plugin) RegisterRoutes(mux plugin.Router) error {
	if mux == nil {
		return fmt.Errorf("webhook-ingest: nil mux")
	}
	// Inbound webhook endpoint -- no tenant auth required.
	// Source ID in the URL identifies the tenant.
	mux.HandleFunc("POST /ingest/{source_id}", p.handleIngestWebhook)

	// Management endpoints -- require tenant auth.
	mux.HandleFunc("GET /ingest/sources", p.handleListSources)
	mux.HandleFunc("POST /ingest/sources", p.handleCreateSource)
	mux.HandleFunc("GET /ingest/sources/{id}", p.handleGetSource)
	mux.HandleFunc("DELETE /ingest/sources/{id}", p.handleDeleteSource)
	mux.HandleFunc("GET /ingest/events", p.handleListEvents)
	return nil
}

// ---- helpers ----

func (p *Plugin) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (p *Plugin) writeError(w http.ResponseWriter, status int, msg string) {
	p.writeJSON(w, status, map[string]string{"error": msg})
}

// WebhookIngestSecretName is the tenant-secret name a webhook_sources row's
// signing secret is stored under. cleat#1992.
//
// PER-SOURCE, NOT PER-TENANT: a tenant can register more than one source (own
// id, name, source_type), so a single fixed name would collide across a
// tenant's own sources -- tenant secrets are keyed (tenant_id, name), a
// singleton per name. Keying by source id preserves that with no product
// change. Mirrors plugins/notifications/routes.go's WebhookSecretName.
//
// EXPORTED, not package-private: tests/plugin-harness may need the exact same
// name a test seeds under to be readable back by handleIngestWebhook.
func WebhookIngestSecretName(id uuid.UUID) string {
	return "webhook-ingest.source_secret." + id.String()
}

// ---- types ----

type webhookSourceJSON struct {
	ID                  uuid.UUID `json:"id"`
	TenantID            uuid.UUID `json:"tenant_id"`
	Name                string    `json:"name"`
	SourceType          string    `json:"source_type"`
	SecretConfigured    bool      `json:"secret_configured"`
	Enabled             bool      `json:"enabled"`
	CorrelationKeyField string    `json:"correlation_key_field,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type createSourceRequest struct {
	Name       string        `json:"name"`
	SourceType string        `json:"source_type"`
	Secret     plugin.Secret `json:"secret,omitempty"`
	// CorrelationKeyField names a top-level field in the inbound JSON
	// payload whose value becomes this source's events' key2 (cleat#2649,
	// P1). Optional: a source with no field declared publishes with only
	// key1 (its own id) set, so an await_webhook call naming Keys for it
	// can never match -- the field is what makes per-order correlation
	// possible at all for a source shared across many orders.
	CorrelationKeyField string `json:"correlation_key_field,omitempty"`
}

type webhookEventJSON struct {
	ID         uuid.UUID       `json:"id"`
	SourceID   uuid.UUID       `json:"source_id"`
	TenantID   uuid.UUID       `json:"tenant_id"`
	EventType  string          `json:"event_type"`
	Headers    json.RawMessage `json:"headers"`
	Payload    json.RawMessage `json:"payload"`
	ReceivedAt time.Time       `json:"received_at"`
	Processed  bool            `json:"processed"`
}

// ---- POST /ingest/{source_id} ----

func (p *Plugin) handleIngestWebhook(w http.ResponseWriter, r *http.Request) {
	sourceIDStr := r.PathValue("source_id")
	sourceID, err := uuid.Parse(sourceIDStr)
	if err != nil {
		p.writeError(w, 400, "invalid source id")
		return
	}

	// Look up the webhook source.
	//
	// A NAMED cross-tenant read, bound to a SEPARATE variable. cleat#1538.
	//
	// POST /ingest/{source_id} is one of exactly two routes cmd/cleat-worker
	// exempts from auth (main.go, the auth.MiddlewareWithMux call), because the caller
	// is the external system sending the webhook and holds no cleat credential.
	// So r.Context() carries no tenant, and this SELECT -- which has no tenant
	// predicate because the row is HOW the handler learns the tenant -- cannot
	// be scoped to one. webhook_sources carries a policy whose predicate RAISES
	// on an unset tenant, so without this the endpoint answers 500 to every
	// inbound webhook before reaching anything else.
	//
	// `discoverCtx :=`, never `ctx =` or a reassignment of r's context.
	// beginTenantTx tests the cross-tenant marker BEFORE the tenant one, so a
	// ForTenant inside this scope is silently ignored -- carrying the bypass
	// forward would run the event insert, the publish and the signal unscoped.
	// The same rule kafkaconnect's pollConfigs documents for its own discovery
	// query.
	discoverCtx := plugin.AcrossAllTenants(r.Context(),
		"webhook ingest: the source id identifies the tenant, so there is none to scope by")

	// deleted_at IS NULL: a deleted source reads as gone (404), the same as
	// one that never existed, rather than as merely disabled (403) --
	// cleat#2199. handleDeleteSource never removes the row, so without this
	// clause a deleted source's endpoint would keep answering 403 forever
	// instead of behaving like the caller asked it to stop existing.
	var source webhookSourceJSON
	err = plugin.ScanRow(p.db.QueryRow(discoverCtx, `
		SELECT id, tenant_id, name, source_type, secret_configured, enabled, correlation_key_field, created_at, updated_at
		FROM webhook_sources
		WHERE id = $1 AND deleted_at IS NULL
	`, sourceID), &source.ID, &source.TenantID, &source.Name, &source.SourceType,
		&source.SecretConfigured, &source.Enabled,
		&source.CorrelationKeyField, &source.CreatedAt, &source.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		p.writeError(w, 404, "source not found")
		return
	}
	if err != nil {
		p.logger.Error("webhook-ingest: lookup source", "source_id", sourceID, "error", err)
		p.writeError(w, 500, "failed to look up source")
		return
	}

	if !source.Enabled {
		p.writeError(w, 403, "source is disabled")
		return
	}

	// Everything from here runs as the tenant the source belongs to. Derived
	// from r.Context() rather than from discoverCtx: narrowing a bypassed
	// context is a no-op, so a ForTenant built on discoverCtx would leave every
	// statement below cross-tenant while reading as though it were scoped.
	tenantCtx := plugin.ForTenant(r.Context(), source.TenantID)

	// Read the request body.
	body, ok := plugin.ReadBody(w, r)
	if !ok {
		return
	}

	// Verify HMAC-SHA256 signature. cleat#1992/#2172, owner decision (b): a
	// signing secret is now REQUIRED on every source -- handleCreateSource
	// refuses to create one without it -- so an unsigned request is never
	// accepted, on any source, unconditionally.
	//
	// secret_configured is checked first rather than assumed true: it is the
	// row's own record of what handleCreateSource actually enforced, and
	// refusing here rather than proceeding to a lookup keeps this handler
	// correct even against a row that somehow lacks one (there is no such
	// path today, but the check is what makes that a refusal instead of a
	// silent unsigned accept if one is ever introduced).
	//
	// The secret itself no longer lives on the row, so this cannot be read
	// off source.Secret. It MUST be readable through the tenant-secrets
	// store: a not-found, an empty value, or any other error all refuse the
	// request rather than falling back to unsigned. A naive `Reveal() != ""`
	// check on a value that failed to load reads as empty and would silently
	// accept the payload unsigned -- exactly the gap this branch exists to
	// close, and what pins it (see the regression test create-then-retire a
	// secret and confirm ingest refuses).
	if !source.SecretConfigured {
		p.logger.Error("webhook-ingest: source has no secret configured",
			"source_id", sourceID)
		p.writeError(w, 503, "signing secret not configured")
		return
	}
	secret, err := p.secrets.ForTenant(source.TenantID.String()).Get(tenantCtx, WebhookIngestSecretName(source.ID))
	if err != nil || secret == "" {
		p.logger.Error("webhook-ingest: signing secret unavailable",
			"source_id", sourceID, "error", err)
		p.writeError(w, 503, "signing secret unavailable")
		return
	}
	sig := r.Header.Get("X-Hub-Signature-256")
	if sig == "" {
		p.writeError(w, 401, "missing signature")
		return
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(sig)) {
		p.writeError(w, 401, "invalid signature")
		return
	}

	// Store request headers as JSON.
	headersMap := make(map[string]string)
	for k, v := range r.Header {
		headersMap[k] = strings.Join(v, ", ")
	}
	headersJSON, err := json.Marshal(headersMap)
	if err != nil {
		p.logger.Error("webhook-ingest: marshal headers", "error", err)
		p.writeError(w, 500, "failed to encode headers")
		return
	}

	// Store the payload. Try to parse as JSON first; if not valid JSON,
	// wrap it as a JSON string.
	var payloadJSON []byte
	if json.Valid(body) {
		payloadJSON = body
	} else {
		payloadJSON, _ = json.Marshal(string(body))
	}

	eventType := r.Header.Get("X-Github-Event")
	if eventType == "" {
		eventType = r.Header.Get("X-Event-Type")
	}
	if eventType == "" {
		eventType = defaultWebhookEventType
	}

	eventID := uuid.New()
	now := time.Now()

	// INSERT ... SELECT ... WHERE EXISTS, not a plain INSERT. cleat-review on
	// #2221: the source lookup above and this INSERT are two separate
	// statements, so a delete landing in between them -- the caller already
	// past the lookup, secret verified, signature checked -- would otherwise
	// still write the event. Guarding the write itself, rather than trusting
	// the read done a few lines up, closes that window regardless of how
	// wide it is.
	//
	// FOR SHARE on the EXISTS subquery on PostgreSQL and MySQL. cleat-review's
	// re-check found the guard above NARROWED the race rather than closing it
	// on PostgreSQL: at its default READ COMMITTED isolation, an uncommitted
	// UPDATE is invisible to a plain read, so an ingest whose EXISTS subquery
	// ran while a delete's transaction was still open (UPDATE applied, not
	// yet committed) saw the pre-delete row -- 201, inserted, signalled
	// inline -- and only then did the delete commit. Measured: one signal
	// delivered, event 'completed'. FOR SHARE makes this subquery a locking
	// read: against a row an open UPDATE already holds, it BLOCKS until that
	// transaction ends, then re-reads under READ COMMITTED's per-statement
	// snapshot rule and sees the committed deleted_at.
	//
	// MySQL does NOT block a plain read here by default, and this used to say
	// it did. A plain InnoDB SELECT never blocks -- it is always a
	// non-locking consistent read. What actually closes the gap at MySQL's
	// default REPEATABLE READ is narrower: this is an INSERT ... SELECT, and
	// InnoDB takes shared next-key locks on the rows the SELECT half reads,
	// but only at REPEATABLE READ -- at READ COMMITTED (which
	// docs/reference/database-backends.md recommends for this dialect) it is
	// a plain consistent read like any other and does not block. cleat#2242,
	// cleat-review: removing FOR SHARE stayed green at REPEATABLE READ and
	// raced (201 before the delete committed) at READ COMMITTED, which is
	// what the "mysql" and "mysql_read_committed" subtests below pin. FOR
	// SHARE is what forces the lock at either isolation level, so it stays
	// unconditional for MySQL rather than being an isolation-dependent nicety.
	//
	// SQL Server does NOT get the same guarantee for free, and this used to
	// say it did. That is true only with READ_COMMITTED_SNAPSHOT (RCSI) off.
	// docs/reference/database-backends.md recommends RCSI ON, and under RCSI
	// a plain SELECT reads a row-versioned snapshot instead of blocking on
	// the open UPDATE's lock -- so on the recommended configuration this
	// subquery would read the pre-delete row and race exactly like the
	// PostgreSQL case above, with no FOR SHARE syntax available to close it.
	//
	// WITH (REPEATABLEREAD), not READCOMMITTEDLOCK: the first hint tried.
	// cleat-review measured both over 1000+ jittered concurrent
	// ingest/delete pairs with RCSI on: develop (no hint) raced 204 times and
	// deadlocked 79; READCOMMITTEDLOCK raced 0 times but deadlocked 11-15 per
	// 1000 -- it releases the shared lock right after the read, leaving a
	// window where the ingest's FK check waits on the delete's exclusive
	// lock while the delete's own cancel UPDATE waits on the ingest's new
	// event row, and SQL Server resolves that by killing the DELETE (a 500,
	// source left live). REPEATABLEREAD holds the shared lock to the end of
	// the statement -- the same semantics FOR SHARE gives PostgreSQL and
	// MySQL -- and raced 0 times with 0 deadlocks over 2000 pairs. cleat#2237.
	//
	// The residual: an ingest that reads and commits ENTIRELY before the
	// delete's transaction begins is not a race at either isolation level --
	// it is the ordinary "the event arrived before the delete" case, and
	// history from before a delete is exactly what cleat#2199 keeps.
	//
	// $8, not a second $2: MySQL's Rebind turns each $N occurrence into a `?`
	// bound by textual position, not by its number (see CLAUDE.md's "MySQL
	// binds `?` by APPEARANCE" and the identical fix already applied to this
	// package's handleCreateSource and notifications' handleCreateWebhook).
	// Reusing $2 for the EXISTS clause would work on PostgreSQL and SQL
	// Server, which bind by number, and silently misalign every MySQL
	// argument after it. sourceID is passed twice, once per placeholder.
	existsGuard := "SELECT 1 FROM webhook_sources"
	if p.dialect == plugin.DialectMSSQL {
		existsGuard += " WITH (REPEATABLEREAD)"
	}
	existsGuard += " WHERE id = $8 AND deleted_at IS NULL"
	if p.dialect != plugin.DialectMSSQL {
		existsGuard += " FOR SHARE"
	}
	rowsInserted, err := p.db.Exec(tenantCtx, fmt.Sprintf(`
		INSERT INTO webhook_events (id, source_id, tenant_id, event_type, headers, payload, received_at, processed)
		SELECT $1, $2, $3, $4, $5, $6, $7, false
		WHERE EXISTS (%s)
	`, existsGuard), eventID, sourceID, source.TenantID, eventType, string(headersJSON), string(payloadJSON), now, sourceID)
	if err != nil {
		p.logger.Error("webhook-ingest: store event", "error", err)
		p.writeError(w, 500, "failed to store event")
		return
	}
	if rowsInserted == 0 {
		// The source was deleted after the lookup above and before this
		// statement ran. Same response as if it had never been found --
		// the caller asked to send a webhook to a source that, by the time
		// the write actually happened, no longer accepts one.
		p.writeError(w, 404, "source not found")
		return
	}

	p.logger.Info("webhook-ingest: event received",
		"event_id", eventID,
		"source_id", sourceID,
		"tenant", source.TenantID,
		"event_type", eventType,
	)

	// ---- Publish as an event through the event-triggers system ----

	// Build event data that includes both headers and payload.
	payloadData := webhookPayload(body)

	eventData := map[string]any{
		"source_id":   sourceID.String(),
		"source_name": source.Name,
		"webhook_id":  eventID.String(),
		"event_type":  eventType,
		"headers":     headersMap,
		"payload":     payloadData,
	}

	eventDataJSON, err := json.Marshal(eventData)
	if err != nil {
		p.logger.Error("webhook-ingest: marshal event data", "error", err)
		p.writeError(w, 500, "failed to build event")
		return
	}

	// key1 = this source's own id, ALWAYS -- not conditional on
	// CorrelationKeyField being set. cleat#2649, owner decision: source
	// identity has to be part of every event's correlation key, not only a
	// tenant-configured one, or two sources that both leave the field unset
	// (or that happen to declare the same field name) could wake each
	// other's awaiters the moment both share event_type's "webhook" default.
	// The full claim/register match is (tenant_id, event_type, key1, key2,
	// key3) together (plugins/eventtriggers/queries.go), so key1 alone
	// already makes every source's events disjoint from every other
	// source's regardless of what event_type collapses to.
	//
	// key2 is this source's declared field, extracted from the parsed
	// payload -- empty if the source declares none, extraction fails, or
	// the value doesn't fit a correlation key slot (keySlots' own 128-byte
	// / no-trailing-space rules). A source with no usable key2 still
	// publishes (key1 alone is a valid, if only source-scoped rather than
	// per-order, correlation), it just cannot be the target of an
	// await_webhook call that also passes Keys naming an order id -- the
	// same "found:false forever, no crash" shape any correlation mismatch
	// already has.
	keys := []string{sourceID.String()}
	if source.CorrelationKeyField != "" {
		if v, ok := extractCorrelationKeyValue(body, source.CorrelationKeyField); ok {
			keys = append(keys, v)
		} else {
			p.logger.Warn("webhook-ingest: correlation_key_field configured but not usable on this payload",
				"source_id", sourceID, "field", source.CorrelationKeyField, "event_id", eventID)
		}
	}

	matched, pubErr := eventtriggers.PublishEvent(
		tenantCtx, p.db, p.logger, p.env,
		eventID, source.TenantID, eventType, eventDataJSON, keys,
	)
	if pubErr != nil {
		p.logger.Error("webhook-ingest: publish event failed", "error", pubErr)
	} else if matched > 0 {
		p.logger.Info("webhook-ingest: event triggered workflows",
			"event_id", eventID,
			"workflows_started", matched,
		)
	}

	p.writeJSON(w, 201, map[string]any{
		"id":         eventID,
		"event_type": eventType,
		"received":   true,
	})
}

// ---- GET /ingest/sources ----

func (p *Plugin) handleListSources(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	// deleted_at IS NULL: a soft-deleted source (cleat#2199) is gone from the
	// tenant's own listing, the same as what "delete" should mean to the
	// caller, even though the row survives underneath for admin.drop_tenant
	// and for GET /ingest/events, which is deliberately NOT filtered the
	// same way -- see handleDeleteSource.
	rows, err := p.db.Query(r.Context(), `
		SELECT id, tenant_id, name, source_type, secret_configured, enabled, correlation_key_field, created_at, updated_at
		FROM webhook_sources
		WHERE tenant_id = $1 AND deleted_at IS NULL
		ORDER BY created_at DESC
	`, tid)
	if err != nil {
		p.logger.Error("webhook-ingest: list sources", "error", err)
		p.writeError(w, 500, "failed to list sources")
		return
	}
	defer rows.Close()

	var sources []webhookSourceJSON
	for rows.Next() {
		var s webhookSourceJSON
		if err := plugin.ScanRow(rows, &s.ID, &s.TenantID, &s.Name, &s.SourceType,
			&s.SecretConfigured, &s.Enabled,
			&s.CorrelationKeyField, &s.CreatedAt, &s.UpdatedAt); err != nil {
			p.logger.Error("webhook-ingest: scan source", "error", err)
			continue
		}
		sources = append(sources, s)
	}

	if sources == nil {
		sources = []webhookSourceJSON{}
	}

	p.writeJSON(w, 200, sources)
}

// ---- POST /ingest/sources ----

func (p *Plugin) handleCreateSource(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	body, ok := plugin.ReadBody(w, r)
	if !ok {
		return
	}

	// signal_workflow_id/signal_name were retired in cleat#2689 along with
	// the static push-to-signal mechanism they configured
	// (background.go, deleted entirely). createSourceRequest no longer
	// declares them, so a plain json.Unmarshal into it silently drops an
	// unknown field -- a caller migrating an old integration would get a
	// 201 and a source that quietly never signals, with nothing telling
	// it why. Reject instead. Ignore a decode error here: a genuinely
	// malformed body is reported once, below, by the real decode.
	var retired struct {
		SignalWorkflowID string `json:"signal_workflow_id"`
		SignalName       string `json:"signal_name"`
	}
	if err := json.Unmarshal(body, &retired); err == nil {
		if retired.SignalWorkflowID != "" || retired.SignalName != "" {
			p.writeError(w, 400, "signal_workflow_id/signal_name were retired in cleat#2689 and no "+
				"longer do anything; use a correlated await_webhook call instead (cleat#2625/#2649)")
			return
		}
	}

	var req createSourceRequest
	if err := json.Unmarshal(body, &req); err != nil {
		p.writeError(w, 400, fmt.Sprintf("invalid JSON: %v", err))
		return
	}
	if req.Name == "" {
		p.writeError(w, 400, "name is required")
		return
	}
	if req.SourceType == "" {
		req.SourceType = "generic"
	}
	// A signing secret is REQUIRED, not optional. cleat#1992/#2172, owner
	// decision (b): every source must verify its inbound requests: an
	// unsigned source can no longer be created, closing off the class of
	// bug this PR's part (a) refuses at ingest time -- there, the row already
	// existed unsigned; here, it is never allowed to.
	if req.Secret.Reveal() == "" {
		p.writeError(w, 400, "secret is required")
		return
	}

	// The ceiling is checked BEFORE the secret is written: a refusal after
	// secrets.Put would leave one orphaned secret per refused create. Not atomic
	// with the INSERT below, so concurrent creates can each see max-1 and overshoot
	// by the number in flight (a bound on growth, not a lock; cleat#5299).
	if !p.checkSourceCeiling(w, r, tid) {
		return
	}

	id := uuid.New()
	now := time.Now()
	const secretConfigured = true

	// The secret is written FIRST. If it fails, nothing else has happened --
	// no orphaned source row. If the INSERT below fails after this succeeds,
	// the secret is orphaned under a name no source row references; harmless
	// (unreachable, never resolved by anything) but logged so it is not a
	// silent leak of key material nobody can account for. cleat#1992, same
	// shape as plugins/notifications/routes.go's handleCreateWebhook.
	if err := p.secrets.Put(r.Context(), WebhookIngestSecretName(id), req.Secret.Reveal()); err != nil {
		p.logger.Error("webhook-ingest: store source secret", "error", err)
		p.writeError(w, 500, plugin.StoreFailureMessage(err))
		return
	}

	// Every placeholder numbered once, strictly increasing: $6 named twice
	// (for created_at and updated_at) would rebind to two SEPARATE "?" on
	// MySQL, in TEXTUAL order -- plugin.Rebind replaces every $N occurrence
	// positionally, not by its number (see CLAUDE.md's "MySQL binds `?` by
	// APPEARANCE") -- while PostgreSQL and SQL Server bind by the number
	// itself. The only ordering that satisfies both is one placeholder per
	// argument, numbered in the same order the arguments are passed, so `now`
	// is passed twice ($6 and $7) rather than reused. Found running this
	// INSERT against real MySQL for the first time (cleat#1992's dialect
	// coverage) -- the in-memory fake driver binds by Ordinal and cannot see
	// this class of defect.
	_, err := p.db.Exec(r.Context(), `
		INSERT INTO webhook_sources (tenant_id, id, name, source_type, secret_configured, enabled, created_at, updated_at, correlation_key_field)
		VALUES ($1, $2, $3, $4, $5, true, $6, $7, $8)
	`, tid, id, req.Name, req.SourceType, secretConfigured, now, now, req.CorrelationKeyField)
	if err != nil {
		p.logger.Error("webhook-ingest: create source",
			"error", err, "orphaned_secret_configured", secretConfigured)
		p.writeError(w, 500, "failed to create source")
		return
	}

	// Build the endpoint URL for this source.
	endpointURL := fmt.Sprintf("/ingest/%s", id)

	p.logger.Info("webhook-ingest: source created", "id", id, "tenant", tid)

	p.writeJSON(w, 201, map[string]any{
		"id":                    id,
		"tenant_id":             tid,
		"name":                  req.Name,
		"source_type":           req.SourceType,
		"secret_configured":     secretConfigured,
		"correlation_key_field": req.CorrelationKeyField,
		"enabled":               true,
		"endpoint_url":          endpointURL,
		"created_at":            now,
		"updated_at":            now,
	})
}

// liveSourceCount counts the tenant's webhook sources that are not soft-deleted.
// Deleting a source sets deleted_at (handleDeleteSource), so a count that ignored
// it would keep a tenant at its ceiling after it deleted sources.
func (p *Plugin) liveSourceCount(ctx context.Context, tid uuid.UUID) (int64, error) {
	var n int64
	err := plugin.ScanRow(p.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM webhook_sources WHERE tenant_id = $1 AND deleted_at IS NULL`, tid), &n)
	return n, err
}

// checkSourceCeiling answers a create that would exceed the tenant's source
// ceiling, and reports whether the create may go on. It writes the response when
// it returns false. A ceiling of 0 is off. A count that cannot be read refuses the
// create (500): an unreadable count must not let the number grow unbounded.
func (p *Plugin) checkSourceCeiling(w http.ResponseWriter, r *http.Request, tid uuid.UUID) bool {
	limit := p.maxSourcesPerTenant
	if limit <= 0 {
		return true
	}
	n, err := p.liveSourceCount(r.Context(), tid)
	if err != nil {
		p.logger.Error("webhook-ingest: counting the tenant's sources failed; refusing the create",
			"tenant", tid, "error", err)
		p.writeError(w, 500, "failed to check the webhook source limit")
		return false
	}
	if n >= limit {
		p.logger.Warn("webhook-ingest: refused a source over the ceiling",
			"tenant", tid, "sources", n, "limit", limit)
		p.writeError(w, 429, fmt.Sprintf(
			"webhook source limit reached: this tenant has %d of at most %d sources (%s)",
			n, limit, maxSourcesConfigKey))
		return false
	}
	return true
}

// ---- GET /ingest/sources/{id} ----

func (p *Plugin) handleGetSource(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid source id")
		return
	}

	// deleted_at IS NULL -- see handleListSources.
	var s webhookSourceJSON
	err = plugin.ScanRow(p.db.QueryRow(r.Context(), `
		SELECT id, tenant_id, name, source_type, secret_configured, enabled, correlation_key_field, created_at, updated_at
		FROM webhook_sources
		WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL
	`, id, tid), &s.ID, &s.TenantID, &s.Name, &s.SourceType,
		&s.SecretConfigured, &s.Enabled,
		&s.CorrelationKeyField, &s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		p.writeError(w, 404, "source not found")
		return
	}
	if err != nil {
		p.logger.Error("webhook-ingest: get source", "error", err)
		p.writeError(w, 500, "failed to get source")
		return
	}

	p.writeJSON(w, 200, s)
}

// ---- DELETE /ingest/sources/{id} ----

func (p *Plugin) handleDeleteSource(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid source id")
		return
	}

	// SOFT delete, not a real DELETE. cleat#2199:
	// webhook_events.source_id REFERENCES webhook_sources(id) with no ON
	// DELETE action, so removing the row 500s on PostgreSQL/SQL Server for
	// any source with at least one event, and orphans webhook_events rows on
	// MySQL (InnoDB ignores an inline-column REFERENCES). Nothing is removed
	// now, so the FK is never exercised on any dialect.
	//
	// enabled = false is not redundant with deleted_at: it is what
	// handleIngestWebhook's disabled-source check (above) already enforces,
	// kept in lockstep so a deleted source is ALSO a disabled one by every
	// existing rule, not just the new deleted_at-scoped ones added here.
	//
	// The WHERE clause's `deleted_at IS NULL` makes a second DELETE of an
	// already-deleted source read the same as one that never existed: rows
	// affected is 0 either way, and this returns 404 -- same as today's
	// pre-#2199 behaviour for a repeat delete, so this is not a new
	// idempotency contract, just one that no longer depends on the row
	// having been physically removed.
	//
	// BOTH UPDATES BELOW SHARE ONE TRANSACTION. Originally cleat-review on
	// #2221: an event ingested before the delete, whose inline signal failed
	// (the SignalWorkflow call handleIngestWebhook made at the time), was
	// left processed=false, status='pending' -- and nothing about the delete
	// stopped the background retry sweep (background.go's processBatch,
	// since removed -- cleat#2689) from later delivering it to the bound
	// workflow. That specific mechanism is gone, but the reason for keeping
	// both statements atomic is not just that one bug: doing this in the
	// same transaction as the soft-delete means the two statements can never
	// observably disagree -- no reader (GET /ingest/events, or the
	// ingested_events cancellation just below) can see the source marked
	// deleted while a pending event for it still reads as live, or the
	// reverse.
	tx, err := p.db.Begin(r.Context())
	if err != nil {
		p.logger.Error("webhook-ingest: begin delete source", "error", err)
		p.writeError(w, 500, "failed to delete source")
		return
	}

	rows, err := tx.Exec(r.Context(), `
		UPDATE webhook_sources
		SET enabled = false, deleted_at = $1
		WHERE id = $2 AND tenant_id = $3 AND deleted_at IS NULL
	`, time.Now(), id, tid)
	if err != nil {
		tx.Rollback()
		p.logger.Error("webhook-ingest: delete source", "error", err)
		p.writeError(w, 500, "failed to delete source")
		return
	}
	if rows == 0 {
		tx.Rollback()
		p.writeError(w, 404, "source not found")
		return
	}

	// processed = true / status = 'cancelled': this table's only two live
	// values as of cleat#2689 (the legacy signal-push retry sweep that used
	// to also produce 'completed'/'dead_letter' is retired). This UPDATE by
	// itself does not stop awaitWebhook's claim -- that claims from
	// eventtriggers' ingested_events, not from this table -- it exists so
	// GET /ingest/events reports a deleted source's events as settled rather
	// than forever 'pending'. The THIRD statement below is what actually
	// closes off delivery through the claim path.
	if _, err := tx.Exec(r.Context(), `
		UPDATE webhook_events
		SET status = 'cancelled', processed = true, error_msg = 'source deleted'
		WHERE source_id = $1 AND tenant_id = $2 AND processed = false
		  AND (status = 'pending' OR status IS NULL)
	`, id, tid); err != nil {
		tx.Rollback()
		p.logger.Error("webhook-ingest: cancel pending events on delete", "error", err)
		p.writeError(w, 500, "failed to delete source")
		return
	}

	// THIRD statement, same transaction, same reasoning as the one above --
	// cleat#2649. Once await_webhook claims from eventtriggers' own
	// ingested_events (key1 = this source's id) instead of webhook_events,
	// cleat#2199's guarantee ("no event of a deleted source ever reaches an
	// awaiting workflow") has to reach THAT table too, or a webhook ingested
	// before the delete but not yet claimed would still be handed to a
	// workflow racing this delete -- silently reopening the exact bug
	// cleat#2199 closed, through the new claim path instead of the old one.
	// key1 = id.String() is safe with no event_type filter: key1 is always
	// this source's own id (routes.go's handleIngestWebhook), and no other
	// plugin or source ever writes that value into ingested_events.key1, so
	// this can only ever match rows this source itself published.
	//
	// dispatch_processed = true is ALSO set here, and it did not need to be
	// before cleat#2663/#2822 split it from `processed`: this UPDATE relied
	// on the shared column to block eventtriggers' subscription-dispatch
	// sweep (queryUnprocessedEvents) too, as a side effect rather than by
	// design. After the split, `processed` alone stops delivery to an
	// AWAITER but no longer stops a matching event_subscriptions row from
	// being dispatched for a deleted source's event. Decided in #2822
	// (closing #2820, which asked the question): a deleted source's events
	// are inert on both paths, matching webhook_events' own cancellation.
	if _, err := tx.Exec(r.Context(), `
		UPDATE ingested_events
		SET status = 'cancelled', processed = true, dispatch_processed = true, error_msg = 'source deleted'
		WHERE tenant_id = $1 AND key1 = $2 AND processed = false
	`, tid, id.String()); err != nil {
		tx.Rollback()
		p.logger.Error("webhook-ingest: cancel pending correlated events on delete", "error", err)
		p.writeError(w, 500, "failed to delete source")
		return
	}

	if err := tx.Commit(); err != nil {
		p.logger.Error("webhook-ingest: commit delete source", "error", err)
		p.writeError(w, 500, "failed to delete source")
		return
	}

	// Best-effort, and no longer merely a courtesy: retiring the secret is
	// now the FIRST of two independent things that stop ingestion (the
	// second is deleted_at, above) -- handleIngestWebhook's signature check
	// already refuses on any secret-load error rather than falling back
	// unsigned, so the secret becomes unusable the moment this succeeds,
	// regardless of the flag. A failure here still doesn't fail the delete:
	// the source row is already marked deleted, which is the operation the
	// caller asked for and got, and deleted_at alone is sufficient to stop
	// ingestion even if this retire call never completes. Logged rather
	// than turned into a 500 for an otherwise-successful delete. cleat#1992,
	// same shape as plugins/notifications/routes.go's handleDeleteWebhook
	// (cleat#2220 tracks the identical FK bug there, not fixed by this PR).
	if _, err := p.secrets.Retire(r.Context(), WebhookIngestSecretName(id)); err != nil {
		p.logger.Error("webhook-ingest: retire source secret after delete", "error", err, "id", id)
	}

	p.logger.Info("webhook-ingest: source deleted", "id", id, "tenant", tid)
	w.WriteHeader(http.StatusNoContent)
}

// ---- GET /ingest/events ----

func (p *Plugin) handleListEvents(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	query := `
		SELECT id, source_id, tenant_id, event_type, headers, payload, received_at, processed
		FROM webhook_events
		WHERE tenant_id = $1
	`
	args := []any{tid}
	argIdx := 2

	if sourceIDStr := r.URL.Query().Get("source_id"); sourceIDStr != "" {
		sourceID, err := uuid.Parse(sourceIDStr)
		if err == nil {
			query += fmt.Sprintf(" AND source_id = $%d", argIdx)
			args = append(args, sourceID)
			argIdx++
		}
	}

	if eventType := r.URL.Query().Get("event_type"); eventType != "" {
		query += fmt.Sprintf(" AND event_type = $%d", argIdx)
		args = append(args, eventType)
		argIdx++
	}

	if processedStr := r.URL.Query().Get("processed"); processedStr != "" {
		processed := processedStr == "true"
		query += fmt.Sprintf(" AND processed = $%d", argIdx)
		args = append(args, processed)
		argIdx++
	}

	query += " ORDER BY received_at DESC"
	// plugin.LimitClause, not a literal "LIMIT $N": SQL Server has no LIMIT,
	// only OFFSET/FETCH after an ORDER BY (which this query already has).
	// cleat-review's re-check on #2198 found this endpoint 500ing on MSSQL --
	// the same bug as notifications/routes.go's handleListDeliveries, fixed
	// the same way #2191 already fixed it for /audit/events.
	query += " " + plugin.LimitClause(fmt.Sprintf("$%d", argIdx), p.dialect)
	args = append(args, 100)

	rows, err := p.db.Query(r.Context(), query, args...)
	if err != nil {
		p.logger.Error("webhook-ingest: list events", "error", err)
		p.writeError(w, 500, "failed to list events")
		return
	}
	defer rows.Close()

	var events []webhookEventJSON
	for rows.Next() {
		var (
			e          webhookEventJSON
			headersRaw []byte
			payloadRaw []byte
		)
		if err := plugin.ScanRow(rows,
			&e.ID, &e.SourceID, &e.TenantID, &e.EventType,
			&headersRaw, &payloadRaw, &e.ReceivedAt, &e.Processed,
		); err != nil {
			p.logger.Error("webhook-ingest: scan event", "error", err)
			continue
		}
		e.Headers = json.RawMessage(headersRaw)
		e.Payload = json.RawMessage(payloadRaw)
		events = append(events, e)
	}

	if events == nil {
		events = []webhookEventJSON{}
	}

	p.writeJSON(w, 200, events)
}

// webhookPayload turns an inbound request body into the value that goes into
// the published event's "payload" key.
//
// It returns RAW BYTES for JSON, not a decoded value. Decoding into an `any`
// and letting the caller's json.Marshal re-encode it rewrote any number the
// webhook sent that float64 cannot hold exactly -- silently, and before the
// event reached any database, so converting the column could not have fixed
// it. A json.RawMessage inside a map[string]any is written back verbatim by
// encoding/json, so the payload a caller POSTed is the payload a subscriber
// sees. cleat#1641.
//
// It is a named function rather than four inline lines so that the property
// can be asserted without a database: the handler around it needs one, this
// does not, and the defect was never in the parts that do.
func webhookPayload(body []byte) any {
	if json.Valid(body) {
		return json.RawMessage(body)
	}
	// Not JSON: carried as a string, which json.Marshal will quote and escape.
	return string(body)
}

// extractCorrelationKeyValue reads a top-level field out of an inbound
// webhook's JSON body and returns it as a correlation-key value. cleat#2649.
//
// TOP-LEVEL ONLY, no dotted-path lookup: the field is a tenant-declared name
// (createSourceRequest.CorrelationKeyField), not an expression language, and
// the design doc's own constraint (§1: "cannot index inside a JSON payload
// portably") is about the STORED event table, not this Go-level read of one
// payload at ingest -- but a nested lookup would still be scope this issue
// never asked for, so it stays flat until a real caller needs otherwise.
//
// Returns ("", false) whenever the value would not become a valid, USABLE
// correlation key: body is not JSON, the field is absent, its value isn't a
// JSON string/number/bool (an object or array has no single scalar to
// correlate on), or the value fails keySlots' own rules (over 128 bytes, or
// ends in a space -- see keys.go for why the latter matters on two of three
// dialects). Every one of these is "this webhook can't be correlated by that
// field this time", never a reason to fail the ingest itself: the caller
// falls back to publishing with key1 (source id) alone, which is a valid,
// if source-scoped-only, correlation.
func extractCorrelationKeyValue(body []byte, field string) (string, bool) {
	if !json.Valid(body) {
		return "", false
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		// Valid JSON that isn't an object at the top level (an array, a bare
		// string/number) -- no top-level field to read.
		return "", false
	}
	raw, present := payload[field]
	if !present {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return validCorrelationKeyValue(s)
	}
	// Not a JSON string -- accept a number or bool by its literal text
	// (e.g. an integer order id sent unquoted), reject an object/array/null,
	// which have no single scalar to correlate on.
	//
	// MATCHED BY RAW JSON TEXT, NOT NUMERIC VALUE -- cleat-review's finding
	// on this PR. "order_id":1000 and "order_id":1e3 are the same number
	// and different correlation keys, because correlation matching is
	// always string equality (keys.go), never JSON-aware comparison -- a
	// PSP that serialises the same value two different ways across
	// requests (unlikely for an id, but not impossible for one computed
	// rather than stored verbatim) correlates as if they were different
	// orders. Use a string field for a correlation key where the sender's
	// serialisation is not otherwise pinned.
	var scalar any
	if err := json.Unmarshal(raw, &scalar); err != nil {
		return "", false
	}
	switch scalar.(type) {
	case float64, bool:
		return validCorrelationKeyValue(strings.TrimSpace(string(raw)))
	default:
		return "", false
	}
}

// maxCorrelationKeyBytes mirrors eventtriggers.maxCorrelationKeyBytes
// (keys.go), which is unexported -- keySlots is the only enforcement this
// package could otherwise rely on, and by the time that runs (inside
// PublishEvent) the only recourse is a logged error on every future webhook
// from a misconfigured source. Checking here instead degrades a single
// extraction to "not usable" rather than repeating that error forever.
const maxCorrelationKeyBytes = 128

// validCorrelationKeyValue applies keySlots' own constraints (keys.go) so an
// extracted value that would fail there is treated as "not usable" here
// instead of surfacing as a PublishEvent error on every future webhook from
// this source -- the caller is external, so a configuration mismatch (a
// field whose values run long) must degrade rather than break ingest.
func validCorrelationKeyValue(v string) (string, bool) {
	if v == "" || len(v) > maxCorrelationKeyBytes || strings.HasSuffix(v, " ") {
		return "", false
	}
	return v, true
}
