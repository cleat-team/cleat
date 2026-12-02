package notifications

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

func (p *Plugin) RegisterRoutes(mux plugin.Router) error {
	if mux == nil {
		return fmt.Errorf("notifications: nil mux")
	}
	mux.HandleFunc("POST /webhooks", p.handleCreateWebhook)
	mux.HandleFunc("GET /webhooks", p.handleListWebhooks)
	mux.HandleFunc("GET /webhooks/{id}", p.handleGetWebhook)
	mux.HandleFunc("PUT /webhooks/{id}", p.handleUpdateWebhook)
	mux.HandleFunc("DELETE /webhooks/{id}", p.handleDeleteWebhook)
	mux.HandleFunc("GET /webhooks/{id}/deliveries", p.handleListDeliveries)
	mux.HandleFunc("POST /webhooks/{id}/deliveries/{delivery_id}/redeliver", p.handleRedeliver)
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

// WebhookSecretName is the tenant-secret name a webhook_config row's signing
// secret is stored under. cleat#1992.
//
// PER-WEBHOOK, NOT PER-TENANT: a tenant can register more than one webhook
// (own id, url, event filter), so a single fixed name would collide across a
// tenant's own webhooks -- tenant secrets are keyed (tenant_id, name), a
// singleton per name. Keying by webhook id preserves that with no product
// change. Mirrors plugins/datadogexport/routes.go's DatadogAPIKeySecretName.
func WebhookSecretName(id uuid.UUID) string {
	return "notifications.webhook_secret." + id.String()
}

// webhookExistsSQL returns dialect-specific SQL that checks whether a
// webhook_config row exists for a given (id, tenant_id) pair, scanned into a
// Go bool. `SELECT EXISTS(...)` as a top-level select list expression is
// valid PostgreSQL and MySQL but not T-SQL -- SQL Server has no boolean
// column type, so it needs `CASE WHEN EXISTS(...) THEN 1 ELSE 0 END`. Same
// shape, same reason, as plugin/migration.go's checkPluginMigrationSQL.
// Found by cleat-review running sendWebhook and handleListDeliveries against
// real SQL Server for the first time -- every call failed outright, since
// SELECT EXISTS(...) is not valid syntax there at all.
//
// deleted_at IS NULL: a soft-deleted webhook reads as gone (404/not found),
// the same as one that never existed, rather than as merely disabled --
// cleat#2220, matching the treatment cleat#2199 gave webhookingest's sources.
// Both of this function's callers (handleListDeliveries, sendWebhook) rely on
// this to refuse a deleted webhook's own sub-resources and new deliveries,
// not just the config row itself.
func webhookExistsSQL(d plugin.Dialect) string {
	if d == plugin.DialectMSSQL {
		return `SELECT CASE WHEN EXISTS(SELECT 1 FROM webhook_config WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL) THEN 1 ELSE 0 END`
	}
	return `SELECT EXISTS(SELECT 1 FROM webhook_config WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL)`
}

// ---- types ----

type webhookConfigJSON struct {
	ID               uuid.UUID `json:"id"`
	TenantID         uuid.UUID `json:"tenant_id"`
	URL              string    `json:"url"`
	SecretConfigured bool      `json:"secret_configured"`
	Events           []string  `json:"events"`
	Enabled          bool      `json:"enabled"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	// Name is the caller-set name, or null for a webhook that has none. cleat#3538.
	Name *string `json:"name"`
}

type createWebhookRequest struct {
	URL    string        `json:"url"`
	Secret plugin.Secret `json:"secret,omitempty"`
	Events []string      `json:"events"`
	Name   *string       `json:"name,omitempty"`
}

type updateWebhookRequest struct {
	URL     *string        `json:"url,omitempty"`
	Secret  *plugin.Secret `json:"secret,omitempty"`
	Events  *[]string      `json:"events,omitempty"`
	Enabled *bool          `json:"enabled,omitempty"`
	Name    *string        `json:"name,omitempty"`
}

// webhookNameIndex is the unique index (v8) that makes a name unique per tenant among live rows. The
// duplicate-name classifier below matches on it, so a collision on any other key is not reported as one.
const webhookNameIndex = "uq_webhook_config_tenant_name"

// webhookNamePattern is the whole of what a name may be: lowercase ASCII, digits, '.', '_' and '-', starting
// with a letter or digit, at most 128 characters. It is narrow on purpose. MySQL and SQL Server compare
// text case-insensitively by default and PostgreSQL does not, so any name that differs only by case would
// be unique on one and a duplicate on another; no name that can be written here has that property.
var webhookNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

const webhookNameRule = "name must be 1 to 128 characters of a-z, 0-9, '.', '_' or '-', starting with a letter or digit"

// webhookNamePrefixRule is what a name_prefix may be. A string is a prefix of some valid name if and only if
// it is itself a valid name, so it is checked with validWebhookName; it may be shorter than a name and may end
// in '.', '_' or '-'.
const webhookNamePrefixRule = "name_prefix must be 1 to 128 characters of a-z, 0-9, '.', '_' or '-', starting with a letter or digit (it may end in '.', '_' or '-')"

func validWebhookName(n string) bool { return webhookNamePattern.MatchString(n) }

// isDuplicateWebhookName reports whether err is the unique index on (tenant_id, name) refusing a write. It
// asks for the index NAME, not just "duplicate": every dialect's message carries the index (PostgreSQL
// `unique constraint "uq_..."`, MySQL `for key 'webhook_config.uq_...'`, SQL Server `with unique index
// 'uq_...'`), and a classifier that accepted any duplicate would call a collision on some other key a
// taken name.
func isDuplicateWebhookName(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate") && strings.Contains(msg, webhookNameIndex)
}

type deliveryJSON struct {
	ID            uuid.UUID       `json:"id"`
	WebhookID     uuid.UUID       `json:"webhook_id"`
	EventType     string          `json:"event_type"`
	Payload       json.RawMessage `json:"payload"`
	Status        string          `json:"status"`
	AttemptCount  int             `json:"attempt_count"`
	LastAttemptAt *time.Time      `json:"last_attempt_at,omitempty"`
	NextAttemptAt *time.Time      `json:"next_attempt_at,omitempty"`
	DeliveredAt   *time.Time      `json:"delivered_at,omitempty"`
	ResponseCode  *int            `json:"response_code,omitempty"`
	ResponseBody  *string         `json:"response_body,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`

	// RedeliveryCount is how many times an operator has put this delivery back after it failed
	// (cleat#3612). LastRedeliveredAt and LastRedeliveredBy say when and who; the latter is
	// absent when nothing resolved an identity for the request, which is not an error.
	RedeliveryCount   int        `json:"redelivery_count"`
	LastRedeliveredAt *time.Time `json:"last_redelivered_at,omitempty"`
	LastRedeliveredBy *string    `json:"last_redelivered_by,omitempty"`
}

// deliverySelectColumns is the column list scanDelivery reads, in its order.
const deliverySelectColumns = `id, webhook_id, event_type, payload, status, attempt_count,
			       last_attempt_at, next_attempt_at, delivered_at,
			       response_code, response_body, created_at,
			       redelivery_count, last_redelivered_at, last_redelivered_by`

// scanDelivery reads one row selected with deliverySelectColumns.
func scanDelivery(s interface{ Scan(...any) error }) (deliveryJSON, error) {
	var (
		d                 deliveryJSON
		payloadRaw        []byte
		lastAttemptAt     sql.NullTime
		nextAttemptAt     sql.NullTime
		deliveredAt       sql.NullTime
		responseCode      sql.NullInt64
		responseBody      sql.NullString
		lastRedeliveredAt sql.NullTime
		lastRedeliveredBy sql.NullString
	)
	if err := plugin.ScanRow(s,
		&d.ID, &d.WebhookID, &d.EventType, &payloadRaw,
		&d.Status, &d.AttemptCount,
		&lastAttemptAt, &nextAttemptAt, &deliveredAt,
		&responseCode, &responseBody, &d.CreatedAt,
		&d.RedeliveryCount, &lastRedeliveredAt, &lastRedeliveredBy,
	); err != nil {
		return d, err
	}
	d.Payload = json.RawMessage(payloadRaw)
	if lastAttemptAt.Valid {
		d.LastAttemptAt = &lastAttemptAt.Time
	}
	if nextAttemptAt.Valid {
		d.NextAttemptAt = &nextAttemptAt.Time
	}
	if deliveredAt.Valid {
		d.DeliveredAt = &deliveredAt.Time
	}
	if responseCode.Valid {
		v := int(responseCode.Int64)
		d.ResponseCode = &v
	}
	if responseBody.Valid {
		d.ResponseBody = &responseBody.String
	}
	if lastRedeliveredAt.Valid {
		d.LastRedeliveredAt = &lastRedeliveredAt.Time
	}
	if lastRedeliveredBy.Valid {
		d.LastRedeliveredBy = &lastRedeliveredBy.String
	}
	return d, nil
}

// ---- POST /webhooks ----

func (p *Plugin) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	var req createWebhookRequest
	if !plugin.ReadJSONBody(w, r, &req) {
		return
	}
	if req.URL == "" {
		p.writeError(w, 400, "url is required")
		return
	}
	if req.Events == nil {
		req.Events = []string{}
	}
	// A signing secret is REQUIRED, not optional. cleat#1992/#2172, owner
	// decision (b): every webhook must sign the deliveries it sends, so the
	// receiving end can verify them. An unsigned webhook can no longer be
	// created.
	if req.Secret.Reveal() == "" {
		p.writeError(w, 400, "secret is required")
		return
	}

	if req.Name != nil && !validWebhookName(*req.Name) {
		p.writeError(w, 400, webhookNameRule)
		return
	}

	eventsJSON, err := json.Marshal(req.Events)
	if err != nil {
		p.logger.Error("notifications: marshal events", "error", err)
		p.writeError(w, 500, "failed to encode events")
		return
	}

	id := uuid.New()
	now := time.Now()
	const secretConfigured = true

	// The row is written FIRST, the secret AFTER, with a compensating delete
	// if the secret write fails -- the opposite order from before cleat-review
	// on #2198. Secret-first meant every failed INSERT orphaned a secret; on
	// MySQL the INSERT below failed on EVERY call (the $6, $6 bug this same
	// change fixes), so it was not a rare edge case, it was every create.
	// Row-first still risks a row with secret_configured=true and no secret
	// if the Put fails, which the compensating delete below closes: nothing
	// is left with secretConfigured=true unless Put actually succeeded.
	//
	// Every placeholder numbered once, strictly increasing: $6 named twice
	// (for created_at and updated_at) would rebind to two SEPARATE "?" on
	// MySQL, in TEXTUAL order -- plugin.Rebind replaces every $N occurrence
	// positionally, not by its number (see CLAUDE.md's "MySQL binds `?` by
	// APPEARANCE") -- while PostgreSQL and SQL Server bind by the number
	// itself. The only ordering that satisfies both is one placeholder per
	// argument, numbered in the same order the arguments are passed, so `now`
	// is passed twice ($6 and $7) rather than reused. Same defect, same fix,
	// as plugins/webhookingest/routes.go's handleCreateSource -- found there
	// first; this one was missed in the same PR and caught by cleat-review
	// running POST /webhooks against real MySQL.
	_, err = p.db.Exec(r.Context(), `
			INSERT INTO webhook_config (tenant_id, id, url, secret_configured, events, enabled, created_at, updated_at, name)
			VALUES ($1, $2, $3, $4, $5, true, $6, $7, $8)
		`, tid, id, req.URL, secretConfigured, string(eventsJSON), now, now, req.Name)
	if req.Name != nil && isDuplicateWebhookName(err) {
		// Before the secret is stored, so a refused name leaves no secret behind.
		p.writeError(w, 409, fmt.Sprintf("a webhook named %q already exists", *req.Name))
		return
	}
	if err != nil {
		p.logger.Error("notifications: create webhook", "error", err)
		p.writeError(w, 500, "failed to create webhook")
		return
	}

	if err := p.secrets.Put(r.Context(), WebhookSecretName(id), req.Secret.Reveal()); err != nil {
		p.logger.Error("notifications: store webhook secret", "error", err)
		if _, delErr := p.db.Exec(r.Context(),
			`DELETE FROM webhook_config WHERE id = $1`, id); delErr != nil {
			p.logger.Error("notifications: compensating delete after failed secret store",
				"id", id, "error", delErr)
		}
		p.writeError(w, 500, plugin.StoreFailureMessage(err))
		return
	}

	p.logger.Info("notifications: webhook created", "id", id, "tenant", tid)

	p.writeJSON(w, 201, webhookConfigJSON{
		ID:               id,
		TenantID:         tid,
		URL:              req.URL,
		SecretConfigured: secretConfigured,
		Events:           req.Events,
		Enabled:          true,
		CreatedAt:        now,
		UpdatedAt:        now,
		Name:             req.Name,
	})
}

// ---- GET /webhooks ----

// handleListWebhooks lists the caller's live webhooks, newest first (created_at DESC, then id DESC, so rows
// with an equal timestamp have one order). The answer is a bare JSON array.
//
// Filters: ?name= is an exact lookup (cleat#3538); ?name_prefix= (cleat#4547) keeps the names that start
// with it. Both are checked as names are, so a value that could never match is a 400 and a typo reads as a
// typo; an empty value of either is a 400, and a one-character prefix is allowed. When both are sent both
// apply. A repeated name_prefix or cursor is a 400; a repeated name uses its first value, as before.
// '_' in a prefix is matched literally.
//
// Paging is on only when a non-empty limit or cursor is sent: limit is a positive integer (else 100, at
// most 1000) and the cursor is the X-Next-Cursor of the previous page, present only when a further row
// exists. A request with neither returns every match, as it always did.
func (p *Plugin) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	q := r.URL.Query()
	var namePtr, prefixPtr *string
	if q.Has("name") {
		name := q.Get("name")
		if !validWebhookName(name) {
			p.writeError(w, 400, webhookNameRule)
			return
		}
		namePtr = &name
	}
	if q.Has("name_prefix") {
		if len(q["name_prefix"]) != 1 {
			p.writeError(w, 400, "name_prefix may be given once")
			return
		}
		prefix := q.Get("name_prefix")
		if !validWebhookName(prefix) {
			p.writeError(w, 400, webhookNamePrefixRule)
			return
		}
		prefixPtr = &prefix
	}
	hash := webhookListHash(tid, namePtr, prefixPtr)
	var pos *webhookListPosition
	if q.Has("cursor") {
		if len(q["cursor"]) != 1 {
			p.writeError(w, 400, "cursor may be given once")
			return
		}
		if raw := q.Get("cursor"); raw != "" {
			got, err := decodeWebhookListCursor(raw, hash)
			if err != nil {
				p.writeError(w, 400, err.Error())
				return
			}
			pos = &got
		}
	}
	paging := q.Get("limit") != "" || pos != nil
	limit := webhookListLimit(q.Get("limit"))

	query := `
			SELECT id, url, secret_configured, events, enabled, created_at, updated_at, name
			FROM webhook_config
			WHERE tenant_id = $1 AND deleted_at IS NULL`
	args := []any{tid}
	next := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if namePtr != nil {
		query += ` AND name = ` + next(*namePtr)
	}
	if prefixPtr != nil {
		query += ` AND name LIKE ` + next(likePrefixPattern(*prefixPtr)) + ` ESCAPE '!'`
	}
	if pos != nil {
		// Expanded form of (created_at, id) < ($k, $k+1): valid on all three dialects. The time is bound
		// twice, as two placeholders, so MySQL's by-appearance binding is not relied on for a repeat.
		query += ` AND (created_at < ` + next(pos.CreatedAt) + ` OR (created_at = ` + next(pos.CreatedAt) + ` AND id < ` + next(pos.ID) + `))`
	}
	query += `
			ORDER BY created_at DESC, id DESC`
	if paging {
		// One more than the page, to know whether a further row exists.
		query += ` ` + plugin.LimitClause(next(limit+1), p.dialect)
	}

	rows, err := p.db.Query(r.Context(), query, args...)
	if err != nil {
		p.logger.Error("notifications: list webhooks", "error", err)
		p.writeError(w, 500, "failed to list webhooks")
		return
	}
	defer rows.Close()

	var configs []webhookConfigJSON
	for rows.Next() {
		var (
			c         webhookConfigJSON
			eventsRaw []byte
		)
		if err := plugin.ScanRow(rows, &c.ID, &c.URL, &c.SecretConfigured, &eventsRaw, &c.Enabled, &c.CreatedAt, &c.UpdatedAt, &c.Name); err != nil {
			p.logger.Error("notifications: scan webhook", "error", err)
			if paging {
				// A skipped row would make a short page read as the last one.
				p.writeError(w, 500, "failed to list webhooks")
				return
			}
			continue
		}
		c.TenantID = tid
		json.Unmarshal(eventsRaw, &c.Events)
		configs = append(configs, c)
	}
	if paging {
		if err := rows.Err(); err != nil {
			p.logger.Error("notifications: list webhooks", "error", err)
			p.writeError(w, 500, "failed to list webhooks")
			return
		}
		if len(configs) > limit {
			configs = configs[:limit]
			w.Header().Set(hdrWebhookNextCursor, encodeWebhookListCursor(hash, configs[limit-1]))
		}
	}

	if configs == nil {
		configs = []webhookConfigJSON{}
	}

	p.writeJSON(w, 200, configs)
}

// ---- GET /webhooks/{id} ----

func (p *Plugin) handleGetWebhook(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid webhook id")
		return
	}

	var (
		c         webhookConfigJSON
		eventsRaw []byte
	)
	err = plugin.ScanRow(p.db.QueryRow(r.Context(), `
			SELECT id, url, secret_configured, events, enabled, created_at, updated_at, name
			FROM webhook_config
			WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL
		`, id, tid), &c.ID, &c.URL, &c.SecretConfigured, &eventsRaw, &c.Enabled, &c.CreatedAt, &c.UpdatedAt, &c.Name)
	if errors.Is(err, sql.ErrNoRows) {
		p.writeError(w, 404, "webhook not found")
		return
	}
	if err != nil {
		p.logger.Error("notifications: get webhook", "error", err)
		p.writeError(w, 500, "failed to get webhook")
		return
	}

	c.TenantID = tid
	json.Unmarshal(eventsRaw, &c.Events)

	p.writeJSON(w, 200, c)
}

// ---- PUT /webhooks/{id} ----

func (p *Plugin) handleUpdateWebhook(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid webhook id")
		return
	}

	var req updateWebhookRequest
	if !plugin.ReadJSONBody(w, r, &req) {
		return
	}

	// Build dynamic UPDATE query for the fields that are present.
	setClauses := []string{}
	args := []any{}
	argIdx := 1

	if req.URL != nil {
		setClauses = append(setClauses, fmt.Sprintf("url = $%d", argIdx))
		args = append(args, *req.URL)
		argIdx++
	}
	// A signing secret is REQUIRED, not optional (cleat#1992/#2172, owner
	// decision (b)): PUT can ROTATE it but can no longer clear it back to
	// unsigned, so secret_configured has nothing left to set to false and no
	// longer needs its own SET clause -- true from creation onward, always.
	if req.Secret != nil && req.Secret.Reveal() == "" {
		p.writeError(w, 400, "secret cannot be cleared")
		return
	}
	if req.Events != nil {
		eventsJSON, err := json.Marshal(*req.Events)
		if err != nil {
			p.logger.Error("notifications: marshal events", "error", err)
			p.writeError(w, 500, "failed to encode events")
			return
		}
		setClauses = append(setClauses, fmt.Sprintf("events = $%d", argIdx))
		args = append(args, string(eventsJSON))
		argIdx++
	}
	if req.Enabled != nil {
		setClauses = append(setClauses, fmt.Sprintf("enabled = $%d", argIdx))
		args = append(args, *req.Enabled)
		argIdx++
	}
	// A name can be set or changed, not cleared, as the secret can be rotated and not cleared: a webhook
	// that an app looks up by name does not lose that identity by an update that omits the field, and an
	// explicit "" is refused rather than read as "remove it".
	if req.Name != nil {
		if !validWebhookName(*req.Name) {
			p.writeError(w, 400, webhookNameRule)
			return
		}
		setClauses = append(setClauses, fmt.Sprintf("name = $%d", argIdx))
		args = append(args, *req.Name)
		argIdx++
	}

	// A secret rotation carries no SET clause of its own any more -- it goes
	// through p.secrets, not this UPDATE -- so it no longer counts toward
	// setClauses, and the "nothing to update" check has to ask about it
	// separately or a PUT that rotates only the secret would be rejected.
	if len(setClauses) == 0 && req.Secret == nil {
		p.writeError(w, 400, "no fields to update")
		return
	}

	setClauses = append(setClauses, "updated_at = now()")
	args = append(args, id, tid)

	query := fmt.Sprintf(`
			UPDATE webhook_config
			SET %s
			WHERE id = $%d AND tenant_id = $%d AND deleted_at IS NULL
		`, joinSetClauses(setClauses), argIdx, argIdx+1)

	rows, err := p.db.Exec(r.Context(), query, args...)
	if req.Name != nil && isDuplicateWebhookName(err) {
		// Before the secret is rotated: a refused rename changes nothing.
		p.writeError(w, 409, fmt.Sprintf("a webhook named %q already exists", *req.Name))
		return
	}
	if err != nil {
		p.logger.Error("notifications: update webhook", "error", err)
		p.writeError(w, 500, "failed to update webhook")
		return
	}
	if rows == 0 {
		// 0 rows is not "no such webhook" on every dialect. PostgreSQL and SQL Server count the rows
		// MATCHED; MySQL counts rows CHANGED, and its now() has second precision, so an update that
		// changes nothing else and lands in the same second as the row's last one assigns the value it
		// already holds and affects 0 rows for a webhook that exists (cleat#3541). Ask, rather than infer.
		// The same statement the other read paths use, so a deleted webhook, another tenant's and an id
		// that never existed all still answer 404.
		var exists bool
		if err := p.db.QueryRow(r.Context(), webhookExistsSQL(p.dialect), id, tid).Scan(&exists); err != nil {
			p.logger.Error("notifications: check webhook exists", "error", err)
			p.writeError(w, 500, "failed to update webhook")
			return
		}
		if !exists {
			p.writeError(w, 404, "webhook not found")
			return
		}
	}

	// The secret write happens AFTER the row update confirms id belongs to
	// tid -- so a request naming another tenant's (or no) webhook id never
	// reaches p.secrets at all, rather than rotating a secret under the
	// caller's own tenant for an id that is not theirs. req.Secret == nil
	// means the field was omitted (no rotation); req.Secret.Reveal() == ""
	// was already rejected above, so every reachable call here is a rotation.
	if req.Secret != nil {
		if err := p.secrets.Put(r.Context(), WebhookSecretName(id), req.Secret.Reveal()); err != nil {
			p.logger.Error("notifications: rotate webhook secret", "error", err, "id", id)
			p.writeError(w, 500, plugin.StoreFailureMessage(err))
			return
		}
	}

	// Return the updated webhook config.
	var (
		c         webhookConfigJSON
		eventsRaw []byte
	)
	err = plugin.ScanRow(p.db.QueryRow(r.Context(), `
			SELECT id, url, secret_configured, events, enabled, created_at, updated_at, name
			FROM webhook_config
			WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL
		`, id, tid), &c.ID, &c.URL, &c.SecretConfigured, &eventsRaw, &c.Enabled, &c.CreatedAt, &c.UpdatedAt, &c.Name)
	if err != nil {
		p.logger.Error("notifications: re-fetch webhook", "error", err)
		p.writeError(w, 500, "failed to retrieve updated webhook")
		return
	}

	c.TenantID = tid
	json.Unmarshal(eventsRaw, &c.Events)

	p.writeJSON(w, 200, c)
}

// ---- DELETE /webhooks/{id} ----

func (p *Plugin) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid webhook id")
		return
	}

	// A SOFT delete, not a hard one. cleat#2220, matching cleat#2199's shape
	// for webhookingest's sources: a hard DELETE FROM webhook_config hit a
	// foreign key violation on PostgreSQL and SQL Server for any webhook that
	// had ever received a delivery (webhook_delivery.webhook_id REFERENCES
	// webhook_config(id), no ON DELETE action before migrations.go v7) and
	// silently orphaned the delivery rows on MySQL instead. Marking the row
	// deleted rather than removing it keeps webhook_delivery's rows in the
	// DATABASE, for anything auditing what was sent before the webhook was
	// removed, or for a future admin-only endpoint to read them.
	//
	// They are NOT reachable through GET .../deliveries once the webhook is
	// deleted, and this used to say otherwise: handleListDeliveries calls
	// webhookExistsSQL first, which filters deleted_at IS NULL exactly like
	// every other read path here, so it 404s for a deleted webhook's id the
	// same as GET/PUT do (coordinator's #2233 review; see
	// TestADeletedWebhooksPendingDeliveriesAreCancelledNotSent's own
	// "LIST deliveries for deleted webhook: want 404" assertion).
	//
	// Cancelling the webhook's own pending/retrying deliveries in the SAME
	// transaction as the soft-delete, not as a separate step, mirrors
	// cleat#2199's handleDeleteSource exactly: a tenant deleting a webhook
	// is asking cleat to stop sending to it, and without this a delivery
	// already queued (or awaiting its next backoff retry) would still go out
	// after the delete -- background.go's own doc comments describe the
	// existing config-lookup and secret-lookup failure paths that already
	// existed if this were left to happen by the config row simply becoming
	// unreadable, none of which mark the delivery as anything other than
	// "still pending, retried forever". Setting status='cancelled' here
	// stops it at the source rather than relying on deliver() to fail its
	// way to the same place. queryDueDeliveries (background.go) carries an
	// independent deleted_at IS NULL guard on top of this, the same
	// defense-in-depth belt-and-suspenders shape #2199 used for
	// processBatch/awaitWebhook.
	tx, err := p.db.Begin(r.Context())
	if err != nil {
		p.logger.Error("notifications: begin delete transaction", "error", err)
		p.writeError(w, 500, "failed to delete webhook")
		return
	}

	rows, err := tx.Exec(r.Context(), `
			UPDATE webhook_config
			SET enabled = false, deleted_at = now()
			WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL
		`, id, tid)
	if err != nil {
		tx.Rollback()
		p.logger.Error("notifications: delete webhook", "error", err)
		p.writeError(w, 500, "failed to delete webhook")
		return
	}
	if rows == 0 {
		tx.Rollback()
		p.writeError(w, 404, "webhook not found")
		return
	}

	if _, err := tx.Exec(r.Context(), `
			UPDATE webhook_delivery
			SET status = 'cancelled'
			WHERE webhook_id = $1 AND status IN ('pending', 'retrying')
		`, id); err != nil {
		tx.Rollback()
		p.logger.Error("notifications: cancel pending deliveries after delete", "error", err, "id", id)
		p.writeError(w, 500, "failed to delete webhook")
		return
	}

	if err := tx.Commit(); err != nil {
		p.logger.Error("notifications: commit delete webhook", "error", err)
		p.writeError(w, 500, "failed to delete webhook")
		return
	}

	// Best-effort, outside the transaction: the config row is already
	// soft-deleted, which is the operation the caller asked for and got. A
	// failure here leaves a retired-but-not-yet-retired secret pointing at a
	// webhook id no route or sweep will read again (every lookup filters
	// deleted_at IS NULL) -- inert rather than reachable -- so it is logged
	// rather than turned into a 500 for an otherwise-successful delete.
	if _, err := p.secrets.Retire(r.Context(), WebhookSecretName(id)); err != nil {
		p.logger.Error("notifications: retire webhook secret after delete", "error", err, "id", id)
	}

	p.logger.Info("notifications: webhook deleted", "id", id, "tenant", tid)
	w.WriteHeader(http.StatusNoContent)
}

// ---- GET /webhooks/{id}/deliveries ----

func (p *Plugin) handleListDeliveries(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	webhookID, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid webhook id")
		return
	}

	// Verify the webhook belongs to the tenant.
	var exists bool
	err = p.db.QueryRow(r.Context(), webhookExistsSQL(p.dialect),
		webhookID, tid).Scan(&exists)
	if err != nil {
		p.logger.Error("notifications: verify webhook", "error", err)
		p.writeError(w, 500, "failed to verify webhook")
		return
	}
	if !exists {
		p.writeError(w, 404, "webhook not found")
		return
	}

	query := `
			SELECT ` + deliverySelectColumns + `
			FROM webhook_delivery
			WHERE webhook_id = $1
		`
	args := []any{webhookID}
	argIdx := 2

	if statusFilter := r.URL.Query().Get("status"); statusFilter != "" {
		query += fmt.Sprintf(" AND status = $%d", argIdx)
		args = append(args, statusFilter)
		argIdx++
	}

	query += " ORDER BY created_at DESC"
	// plugin.LimitClause, not a literal "LIMIT $N": SQL Server has no LIMIT,
	// only OFFSET/FETCH after an ORDER BY (which this query already has).
	// cleat-review's re-check on #2198 found this endpoint 500ing on MSSQL
	// with "Incorrect syntax near 'LIMIT'" -- the same bug #2191 already
	// fixed the same way for /audit/events.
	query += " " + plugin.LimitClause(fmt.Sprintf("$%d", argIdx), p.dialect)
	args = append(args, 100)

	rows, err := p.db.Query(r.Context(), query, args...)
	if err != nil {
		p.logger.Error("notifications: list deliveries", "error", err)
		p.writeError(w, 500, "failed to list deliveries")
		return
	}
	defer rows.Close()

	var deliveries []deliveryJSON
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			p.logger.Error("notifications: scan delivery", "error", err)
			continue
		}
		deliveries = append(deliveries, d)
	}

	if deliveries == nil {
		deliveries = []deliveryJSON{}
	}

	p.writeJSON(w, 200, deliveries)
}

// ---- POST /webhooks/{id}/deliveries/{delivery_id}/redeliver ----

// redeliveredByMax bounds the recorded identity to what the narrowest column holds
// (VARCHAR(512) on MySQL, NVARCHAR(512) on SQL Server), counted in runes so a UTF-16
// pair cannot push it over.
const redeliveredByMax = 256

// handleRedeliver puts one FAILED delivery back to pending so the sweep sends it again
// (cleat#3612). A delivery that ends failed was otherwise lost to the operator: the payload is
// in the row and no route sent it, which is why a status that an operator repairs from outside
// (a rotated secret, a wrong URL, a receiver that was down longer than the retry window) cannot
// be classed permanent in isPermanentWebhookRefusal.
//
// It accepts a delivery of THIS webhook, in THIS tenant, whose status is failed, and nothing
// else: a pending or retrying one is already going out, a delivered one would be sent twice,
// and a cancelled one belongs to a deleted webhook. Those, and a webhook that is disabled (the
// sweep does not send for it, so the delivery would sit pending and look like a send that did
// not happen), are 409. The reset uses the database clock, as the retry path does.
func (p *Plugin) handleRedeliver(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}
	webhookID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		p.writeError(w, 400, "invalid webhook id")
		return
	}
	deliveryID, err := uuid.Parse(r.PathValue("delivery_id"))
	if err != nil {
		p.writeError(w, 400, "invalid delivery id")
		return
	}
	ctx := r.Context()

	var enabled bool
	err = p.db.QueryRow(ctx,
		`SELECT enabled FROM webhook_config WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL`,
		webhookID, tid).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		p.writeError(w, 404, "webhook not found")
		return
	}
	if err != nil {
		p.logger.Error("notifications: verify webhook", "error", err)
		p.writeError(w, 500, "failed to verify webhook")
		return
	}
	if !enabled {
		p.writeError(w, 409, "webhook is disabled: enable it, then redeliver, or the delivery would wait unsent")
		return
	}

	// The identity is whatever authentication resolved, and NULL when nothing did.
	var by any
	if subject, ok := auth.SubjectFromContext(ctx); ok && subject != "" {
		by = truncateRunes(subject, redeliveredByMax)
	}

	// Every placeholder is numbered once, in the order it appears in the text (CLAUDE.md,
	// "MySQL binds ? by APPEARANCE"). The status guard is the whole decision, and it is in the
	// same single UPDATE as the write, so resends that arrive together cannot both match. That is
	// by construction; the tests do not race two resends.
	query := fmt.Sprintf(`
			UPDATE webhook_delivery
			SET status = 'pending',
			    attempt_count = 0,
			    next_attempt_at = %s,
			    redelivery_count = redelivery_count + 1,
			    last_redelivered_at = %s,
			    last_redelivered_by = $1
			WHERE id = $2 AND webhook_id = $3 AND status = 'failed'
		`, nowSQLExpr(p.dialect), nowSQLExpr(p.dialect))
	n, err := p.db.Exec(ctx, query, by, deliveryID, webhookID)
	if err != nil {
		p.logger.Error("notifications: redeliver", "error", err)
		p.writeError(w, 500, "failed to redeliver")
		return
	}
	if n == 0 {
		// Nothing was reset. Say why, which a rows-affected count cannot.
		var status string
		err := p.db.QueryRow(ctx,
			`SELECT status FROM webhook_delivery WHERE id = $1 AND webhook_id = $2`,
			deliveryID, webhookID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			p.writeError(w, 404, "delivery not found")
			return
		}
		if err != nil {
			p.logger.Error("notifications: read delivery after refused redeliver", "error", err)
			p.writeError(w, 500, "failed to redeliver")
			return
		}
		p.writeError(w, 409, fmt.Sprintf("delivery is %s: only a failed delivery can be redelivered", status))
		return
	}

	d, err := scanDelivery(p.db.QueryRow(ctx,
		`SELECT `+deliverySelectColumns+` FROM webhook_delivery WHERE id = $1 AND webhook_id = $2`,
		deliveryID, webhookID))
	if err != nil {
		p.logger.Error("notifications: read redelivered delivery", "error", err)
		p.writeError(w, 500, "redelivered, but the delivery could not be read back")
		return
	}
	p.logger.Info("notifications: delivery redelivered", "id", deliveryID, "webhook", webhookID, "by", by)
	p.writeJSON(w, 200, d)
}

// truncateRunes returns s cut to at most max runes.
func truncateRunes(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max])
	}
	return s
}

// joinSetClauses joins SET clause fragments with ", ".
func joinSetClauses(clauses []string) string {
	result := ""
	for i, c := range clauses {
		if i > 0 {
			result += ", "
		}
		result += c
	}
	return result
}
