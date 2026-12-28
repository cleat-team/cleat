package notifications

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cleat-team/cleat/plugin"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// RegisterHostFunctions registers workflow-callable functions on the scoped
// function registry. The plugin name is implicit -- each plugin gets its own
// scope, so function names need not be globally unique.
func (p *Plugin) RegisterHostFunctions(scope plugin.FuncRegistry) error {
	if scope == nil {
		return fmt.Errorf("notifications: nil function registry")
	}
	if err := scope.Register(plugin.FuncOptions{Name: "send_webhook", Idempotent: false}, p.sendWebhook); err != nil {
		return err
	}
	return nil
}

// ---- Input/output types ----

type sendWebhookInput struct {
	WebhookID uuid.UUID       `json:"webhook_id"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

type sendWebhookOutput struct {
	DeliveryID uuid.UUID `json:"delivery_id"`
}

// deliveryIDNamespace is the domain prefix of the id sendWebhook derives for a
// delivery (cleat#5300). It is this derivation's own, and ends in NUL, for the
// reason plugins/auditlog's recordEventStepIDNamespace gives: NUL-joined
// fields cannot tell one field holding a NUL from two fields, so two
// derivations sharing a prefix could collide across modes, and a collision
// here is silent -- a second delivery recorded as "already created". Neither
// of auditlog's prefixes (cleat-audit-record-event-v1, ...-step-v1) nor
// kvstore's cleat-kvstore-write-token-v1 is a prefix of this one, and
// engine.DurableCallIdempotencyKey is another domain altogether (SHA-256,
// base32).
//
// Notifications does NOT copy kvstore's separate token-row design. kvstore
// needed a token because a put is conditional and mutable; here the row id IS
// the dedup key and the row itself is the stored answer, so the primary key
// on webhook_delivery.id is the whole uniqueness guard and no migration is
// needed.
const deliveryIDNamespace = "cleat-notifications-send-webhook-delivery-v1\x00"

// sendWebhookDeliveryID derives the delivery id from where the call happens:
// (tenant, workflow, run, step). A crash-replay re-executes the same step of
// the same run, so it derives the same id and finds the row the first
// execution wrote, instead of writing a second one for the same event.
//
// uuid.Nil is the namespace space and the prefix does the domain separation,
// as in auditlog and chainDomain.
func sendWebhookDeliveryID(tenant, workflowID, runID string, step int) uuid.UUID {
	var buf strings.Builder
	buf.WriteString(deliveryIDNamespace)
	buf.WriteString(tenant)
	buf.WriteByte(0)
	buf.WriteString(workflowID)
	buf.WriteByte(0)
	buf.WriteString(runID)
	buf.WriteByte(0)
	buf.WriteString(strconv.Itoa(step))
	return uuid.NewSHA1(uuid.Nil, []byte(buf.String()))
}

// canonicalTenantID is the tenant in the one spelling the id is hashed from AND
// every statement binds, so the hash and the predicates cannot disagree. The
// databases compare a uuid column without regard to case, so two spellings of
// one tenant are one tenant to the guard and would otherwise hash to two ids.
// A tenant that is not a uuid is used as it is.
func canonicalTenantID(tenant string) string {
	if u, err := uuid.Parse(tenant); err == nil {
		return u.String()
	}
	return tenant
}

// deliveryIDFor returns the id for this call and whether it was derived.
//
// An empty RunID is NOT derived: the engine sets RunID and Step on every plugin
// call (engine/plugin_call_context.go), so an empty one is a CallContext built
// by hand, which has no step identity at all. Deriving from ("", 0) would fold
// every such call into one row, so those calls keep a random id, as
// auditlog's recordEvent does. Step 0 WITH a RunID is a real step and derives.
func deliveryIDFor(cc *plugin.CallContext) (uuid.UUID, bool) {
	if cc.RunID == "" {
		return uuid.New(), false
	}
	return sendWebhookDeliveryID(canonicalTenantID(cc.TenantID), cc.WorkflowID, cc.RunID, cc.Step), true
}

// errDeliveryIDConflict is returned when a replayed call names a different
// webhook or event_type than the delivery already recorded for its step.
//
// It is an error and not the existing id because returning webhook A's id to a
// call that named webhook B tells the guest a delivery to B was queued when it
// was not: a silent lost delivery. A real replay rebuilds its input from
// history, so a mismatch means non-deterministic guest code, or code changed
// since the crash. It sticks: every retry of that run, including
// POST /api/workflows/{id}/retry after a dead-letter, rebuilds the same input
// and meets the same row, so an operator who sees it knows the run cannot be
// retried into success.
//
// The payload is deliberately NOT compared. PostgreSQL stores it as JSONB,
// which normalises key order and whitespace, so a byte compare would refuse
// legitimate replays on that dialect only, and a replay may carry a
// time-derived payload.
var errDeliveryIDConflict = errors.New("notifications: delivery id already recorded for a different webhook or event")

// storedDelivery is what the step's existing row says it was created for.
type storedDelivery struct {
	webhookID uuid.UUID
	eventType string
}

// lookupReplayedDelivery returns the delivery already stored under id for this
// tenant's webhook, or nil when there is none. It is called only where the
// derived-id path is about to fail, so the ordinary call pays no extra read.
//
// No deleted_at or enabled filter: a soft-deleted webhook keeps its config row,
// and deliveries cascade only on a hard delete. plugin.ScanRow because SQL
// Server returns UNIQUEIDENTIFIER in mixed-endian byte order.
func (p *Plugin) lookupReplayedDelivery(ctx context.Context, id uuid.UUID, tenant string) (*storedDelivery, error) {
	var got storedDelivery
	err := plugin.ScanRow(p.db.QueryRow(ctx, `
			SELECT d.webhook_id, d.event_type
			FROM webhook_delivery d JOIN webhook_config c ON c.id = d.webhook_id
			WHERE d.id = $1 AND c.tenant_id = $2
		`, id, tenant), &got.webhookID, &got.eventType)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &got, nil
}

// replayedDelivery answers a call whose step already has its delivery: the
// original id if the call names what the row was created for, the conflict
// error if it does not.
func (p *Plugin) replayedDelivery(id uuid.UUID, input sendWebhookInput, got *storedDelivery) (string, error) {
	if got.webhookID != input.WebhookID || got.eventType != input.EventType {
		return "", fmt.Errorf("%w: delivery %s exists for webhook %s event %q, this call named webhook %s event %q",
			errDeliveryIDConflict, id, got.webhookID, got.eventType, input.WebhookID, input.EventType)
	}
	// Wake the loop anyway: a crash between the commit and the first nudge left
	// a pending row that would otherwise wait for the next sweep tick.
	// Idempotent.
	p.nudgeDeliveryLoop()
	p.logger.Info("notifications: delivery already created",
		"delivery_id", id,
		"webhook_id", input.WebhookID,
		"event_type", input.EventType,
		"replay", true,
	)
	out, _ := json.Marshal(sendWebhookOutput{DeliveryID: id})
	return string(out), nil
}

// sqlErrorNumberer is go-mssqldb's mssql.Error, named structurally rather than
// imported, as plugins/eventstore and plugins/kvstore do.
type sqlErrorNumberer interface {
	SQLErrorNumber() int32
}

// isDuplicateKeyError reports whether err is a primary-key or unique-constraint
// violation on d. It is called from exactly ONE place, the delivery INSERT on
// the derived-id path: a random id that collides is a real error, and
// misclassifying another failure as a duplicate would hand back a row that is
// not there. Same arms as plugins/eventstore's helper, including no bare
// 23505/2627/2601 text fallback, since those digits appear in business data.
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
		// 2627: primary-key / unique-constraint violation. 2601: duplicate key
		// row in a unique INDEX.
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
		return postgres() || mysqlArm() || mssqlArm()
	}
}

// ---- Host functions ----

// sendWebhook triggers a webhook delivery from within a workflow. It creates a
// delivery row in 'pending' status, which the background retry loop will pick
// up and deliver. Returns the delivery ID.
//
// The id is derived from (tenant, workflow, run, step) (cleat#5300), so a call
// the engine re-executes after a crash writes no second row and returns the
// first one's id. The registration stays Idempotent: false because two paths
// still create a second row: a CallContext with no RunID (hand-built, never
// from engine dispatch), and a replay whose original row was written by a
// worker from before this change (its id was random). HTTP delivery is still
// at-least-once, so a receiver dedupes on X-Webhook-Delivery regardless.
func (p *Plugin) sendWebhook(ctx context.Context, inputJSON string) (string, error) {
	cc := plugin.CallContextFromContext(ctx)
	if cc == nil || cc.TenantID == "" {
		return "", fmt.Errorf("notifications: no tenant context")
	}

	var input sendWebhookInput
	if err := json.Unmarshal([]byte(inputJSON), &input); err != nil {
		return "", fmt.Errorf("notifications: invalid input: %w", err)
	}
	if input.WebhookID == uuid.Nil {
		return "", fmt.Errorf("notifications: webhook_id is required")
	}
	if input.EventType == "" {
		return "", fmt.Errorf("notifications: event_type is required")
	}
	if input.Payload == nil {
		input.Payload = json.RawMessage("{}")
	}

	// One spelling of the tenant for the hash and for every statement below.
	tenant := canonicalTenantID(cc.TenantID)
	deliveryID, derived := deliveryIDFor(cc)

	// Verify the webhook belongs to the tenant. webhookExistsSQL already
	// filters deleted_at IS NULL, so a soft-deleted webhook reads as not
	// found here exactly as it does through the HTTP routes.
	var exists bool
	err := p.db.QueryRow(ctx, webhookExistsSQL(p.dialect),
		input.WebhookID, tenant).Scan(&exists)
	if err != nil {
		return "", fmt.Errorf("notifications: verify webhook: %w", err)
	}
	if !exists {
		// A replay after the webhook was soft-deleted: the step already ran, so
		// answer it as the first execution did.
		if derived {
			got, lerr := p.lookupReplayedDelivery(ctx, deliveryID, tenant)
			if lerr != nil {
				return "", fmt.Errorf("notifications: look up replayed delivery: %w", lerr)
			}
			if got != nil {
				return p.replayedDelivery(deliveryID, input, got)
			}
		}
		return "", fmt.Errorf("notifications: webhook not found: %s", input.WebhookID)
	}

	now := time.Now()

	// INSERT ... SELECT ... WHERE EXISTS, not a plain INSERT. cleat#2220/#2222,
	// the same race cleat-review found and fixed for webhookingest's
	// handleIngestWebhook (cleat#2199): the existence check above and this
	// INSERT are two separate statements, so a delete landing in between them
	// would otherwise still create a new pending delivery for a webhook the
	// tenant just removed -- one the cancellation in handleDeleteWebhook's own
	// transaction never sees, since it runs before this INSERT exists at all.
	//
	// FOR SHARE on the EXISTS subquery on PostgreSQL and MySQL closes the same
	// READ COMMITTED gap #2221 fixed for webhookingest: at PostgreSQL's
	// default isolation, a plain read does not see an UPDATE inside a still-
	// open transaction, so an INSERT racing an open handleDeleteWebhook
	// transaction would otherwise read the pre-delete row and succeed
	// anyway. FOR SHARE makes the subquery block until that transaction
	// commits or rolls back, then re-reads and sees the committed
	// deleted_at.
	//
	// MySQL does NOT block a plain read here by default, and this used to say
	// it did. A plain InnoDB SELECT never blocks -- it is always a
	// non-locking consistent read. What actually closes the gap at MySQL's
	// default REPEATABLE READ is narrower: this is an INSERT ... SELECT, and
	// InnoDB takes shared next-key locks on the rows the SELECT half reads,
	// but only at REPEATABLE READ -- at READ COMMITTED (which
	// docs/reference/database-backends.md recommends for this dialect) it is
	// a plain consistent read like any other and does not block. cleat#2243,
	// mirroring cleat-review's #2242 finding: removing FOR SHARE stays green
	// at REPEATABLE READ and races (a delivery inserted before the delete
	// commits) at READ COMMITTED, which is what the "mysql" and
	// "mysql_read_committed" subtests below pin. FOR SHARE is what forces
	// the lock at either isolation level, so it stays unconditional for
	// MySQL rather than being an isolation-dependent nicety.
	//
	// SQL Server does NOT get the same guarantee for free, and this used to
	// say it did. That is true only with READ_COMMITTED_SNAPSHOT (RCSI) off.
	// docs/reference/database-backends.md recommends RCSI ON, and under RCSI
	// a plain SELECT reads a row-versioned snapshot instead of blocking on
	// the open UPDATE's lock -- so on the recommended configuration this
	// subquery would read the pre-delete row and race exactly like the
	// PostgreSQL case above, with no FOR SHARE syntax available to close it.
	//
	// WITH (REPEATABLEREAD), not READCOMMITTEDLOCK: the hint this guard
	// shipped with in #2233. cleat-review measured both over 1000+ jittered
	// concurrent send_webhook/delete pairs with RCSI on, on webhookingest's
	// identical guard shape (cleat#2237, cleat#2242): READCOMMITTEDLOCK
	// raced 0 times but deadlocked 11-15 per 1000 -- it releases the shared
	// lock right after the read, leaving a window where the insert's
	// tenant/webhook check waits on the delete's exclusive lock while the
	// delete's own cancel UPDATE waits on the insert's new delivery row, and
	// SQL Server resolves that by killing the DELETE (a 500, source left
	// live). REPEATABLEREAD holds the shared lock to the end of the
	// statement -- the same semantics FOR SHARE gives PostgreSQL and MySQL
	// -- and raced 0 times with 0 deadlocks over 2000 pairs. cleat#2243.
	//
	// The residual: a send_webhook call that reads and commits entirely
	// before a delete's transaction begins is not a race at either isolation
	// level -- it is the ordinary "the delivery was queued before the
	// webhook was removed" case, and queryDueDeliveries' own independent
	// deleted_at guard (background.go) still stops it from ever being
	// attempted.
	existsGuard := "SELECT 1 FROM webhook_config"
	if p.dialect == plugin.DialectMSSQL {
		existsGuard += " WITH (REPEATABLEREAD)"
	}
	// AND enabled (cleat#3539): a DISABLED webhook takes no new deliveries. A plain
	// predicate, with none of the locking above, because the only race it has is
	// benign: a send admitted just before a disable lands is a delivery that the
	// due query then holds, which is what a queued delivery on a disabled webhook
	// is meant to be. The lock exists for delete, whose cancellation would miss a
	// late insert.
	existsGuard += " WHERE id = $6 AND tenant_id = $7 AND deleted_at IS NULL AND " + enabledSQL(p.dialect)
	if p.dialect != plugin.DialectMSSQL {
		existsGuard += " FOR SHARE"
	}
	rowsInserted, err := p.db.Exec(ctx, fmt.Sprintf(`
			INSERT INTO webhook_delivery (id, webhook_id, event_type, payload, status, attempt_count, next_attempt_at, created_at)
			SELECT $1, $2, $3, $4, 'pending', 0, %s, $5
			WHERE EXISTS (%s)
		`, nowSQLExpr(p.dialect), existsGuard),
		deliveryID, input.WebhookID, input.EventType, string(input.Payload), now, input.WebhookID, tenant)
	if err != nil {
		// Site B: the primary key already holds this id. An ordinary replay,
		// or a concurrent twin of this very call.
		if derived && isDuplicateKeyError(err, p.dialect) {
			got, lerr := p.lookupReplayedDelivery(ctx, deliveryID, tenant)
			if lerr != nil {
				return "", fmt.Errorf("notifications: create delivery: %w; look up replayed delivery: %w", err, lerr)
			}
			if got != nil {
				return p.replayedDelivery(deliveryID, input, got)
			}
		}
		return "", fmt.Errorf("notifications: create delivery: %w", err)
	}
	if rowsInserted == 0 {
		// Site C: a replay after a DISABLE. The pre-check ignores enabled and
		// passes, and the guard's AND enabled leaves the SELECT nothing to
		// insert, so there is no duplicate key, only zero rows. Ask whether the
		// step already has its delivery before saying the webhook is disabled.
		if derived {
			got, lerr := p.lookupReplayedDelivery(ctx, deliveryID, tenant)
			if lerr != nil {
				return "", fmt.Errorf("notifications: look up replayed delivery: %w", lerr)
			}
			if got != nil {
				return p.replayedDelivery(deliveryID, input, got)
			}
		}
		// The row existed a moment ago (the check above) and was refused by the
		// guard: disabled, or deleted since. Say which, so a guest can tell a
		// webhook someone paused from one that is gone. webhookExistsSQL is the
		// right question here for the same reason it is the one above: it ignores
		// enabled.
		var stillThere bool
		if err := p.db.QueryRow(ctx, webhookExistsSQL(p.dialect),
			input.WebhookID, tenant).Scan(&stillThere); err == nil && stillThere {
			return "", fmt.Errorf("notifications: webhook disabled: %s", input.WebhookID)
		}
		return "", fmt.Errorf("notifications: webhook not found: %s", input.WebhookID)
	}

	// The row is committed (p.db.Exec returned), so a sweep started now can see
	// it. Wake this worker's delivery loop instead of leaving the first attempt
	// to wait up to deliveryInterval.
	p.nudgeDeliveryLoop()

	p.logger.Info("notifications: delivery created",
		"delivery_id", deliveryID,
		"webhook_id", input.WebhookID,
		"event_type", input.EventType,
	)

	output := sendWebhookOutput{DeliveryID: deliveryID}
	outJSON, _ := json.Marshal(output)
	return string(outJSON), nil
}

// enabledSQL is the predicate for "this webhook_config row is enabled", spelled
// for the dialect: PostgreSQL's column is a boolean, MySQL's is TINYINT(1) and
// SQL Server's is BIT, neither of which is a boolean expression on its own.
// queryDueDeliveries spells the same thing out in each dialect's own variant.
func enabledSQL(d plugin.Dialect) string {
	if d == plugin.DialectPostgres {
		return "enabled"
	}
	return "enabled = 1"
}
