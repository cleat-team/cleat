// Package auditlog provides hash-chained audit events for API access.
// READ (middleware.go): it records retained HTTP requests, creates queryable audit events, and has
// a background retention cleanup.
package auditlog

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

func init() {
	plugin.Register(plugin.PluginInfo{
		Name:        "audit-log",
		Version:     "0.1.0",
		Description: "Comprehensive audit trail of all API access",
		Author:      "cleat",
	}, func() plugin.Plugin {
		return &Plugin{}
	})
}

// New creates a new Plugin instance.
func New() plugin.Plugin {
	return &Plugin{}
}

// queuedAuditEvent is the internal type used for deferred audit writes.
// It is distinct from auditEvent in routes.go which is used for JSON serialization.
type queuedAuditEvent struct {
	// id and ts are fixed when the request finishes, so a retry is idempotent by id and the row
	// says when the request happened (see queue.go).
	id         uuid.UUID
	ts         time.Time
	tenantID   uuid.UUID
	userID     string
	method     string
	path       string
	statusCode int
	ipAddress  string
	userAgent  string
	duration   time.Duration
	// metadata is the JSON document the handler noted for this row (auth.NoteAuditMetadata); "" stores {}.
	metadata string
}

// Plugin implements audit trail recording and querying.
type Plugin struct {
	db      plugin.PluginDB
	mux     plugin.Dispatcher
	logger  *slog.Logger
	config  Config
	dialect plugin.Dialect
	buffer  chan queuedAuditEvent // bounded queue of events waiting for a worker

	// q is the queue's accounting and shutdown state (queue.go).
	q queueState
	// eventsLost reports each lost event to the host; nil when nobody is counting.
	eventsLost func(pluginName, reason string, n int64)

	// READ (Environment.ReadAuditLevels): nil resolves to all.
	readLevels     func(context.Context, uuid.UUID) (plugin.AuditReadLevels, error)
	readLevelCache readLevelCache

	// headsSeen remembers the (tenant, stream) chains whose head row this process has
	// ensured exists, so the steady-state append does not repeat the insert. See
	// ensureHead.
	headsSeen sync.Map

	// now is the retention and read-level cache clock; nil means time.Now (READ: background.go, read_level.go). A test
	// sets it, because the rows it wants expired are hashed and cannot be back-dated.
	now func() time.Time

	// payloads and sealDetailsOn are the record_event seal (cleat#4550, seal.go):
	// details are sealed only when the worker runs --encrypt-sensitive-payloads.
	// payloads is opened for reads whatever the flag says.
	payloads      plugin.Payloads
	sealDetailsOn bool
}

// Config controls audit-log behaviour.
type Config struct {
	// RetentionDays is the access chain's retention window: the rows the HTTP middleware
	// records. Default 90.
	RetentionDays int `json:"retention_days"` // default 90

	// DomainRetentionDays is the domain chain's own retention window: the rows a workflow's
	// record_event writes. Default 90, set in Init beside RetentionDays; a value <= 0 means
	// the default. It is a separate key rather than a share of retention_days so the two
	// chains can age differently (cleat#4543, owner decision).
	DomainRetentionDays int `json:"domain_retention_days"` // default 90

	// The queue (queue.go). Each is used only when positive; the defaults are the ones the
	// owner chose on cleat#2168: an enqueue waits up to 1s for room, a failed append is retried
	// for up to 60s, and shutdown drains for up to 10s.
	BufferSize      int `json:"audit_buffer_size"`       // events waiting for a worker; default 1000
	Workers         int `json:"audit_workers"`           // appends in parallel; default 4
	EnqueueWaitMs   int `json:"audit_enqueue_wait_ms"`   // how long a full queue holds a request; default 1000
	RetryDeadlineMs int `json:"audit_retry_deadline_ms"` // how long an event is retried; default 60000
	ShutdownDrainMs int `json:"audit_shutdown_drain_ms"` // how long shutdown drains; default 10000
}

// Info returns plugin metadata for discovery and documentation.
func (p *Plugin) Info() plugin.PluginInfo {
	return plugin.PluginInfo{
		Name:        "audit-log",
		Version:     "0.1.0",
		Description: "Comprehensive audit trail of all API access",
		Author:      "cleat",
	}
}

// Init initialises the plugin with the given environment.
func (p *Plugin) Init(ctx context.Context, env *plugin.Environment) error {
	if env.Logger != nil {
		p.logger = env.Logger
	} else {
		p.logger = slog.Default()
	}

	p.db = env.DB
	p.mux = env.Mux
	p.dialect = env.Dialect
	p.payloads = env.Payloads
	p.sealDetailsOn = env.EncryptSensitivePayloads

	// Parse config. If no config provided, use safe defaults.
	if len(env.Config) > 0 {
		if err := json.Unmarshal(env.Config, &p.config); err != nil {
			return fmt.Errorf("audit-log: invalid config: %w", err)
		}
	}
	if p.config.RetentionDays <= 0 {
		p.config.RetentionDays = 90
	}
	if p.config.DomainRetentionDays <= 0 {
		p.config.DomainRetentionDays = 90
	}

	p.logger.Info("audit-log: initialized",
		"retention_days", p.config.RetentionDays,
		"domain_retention_days", p.config.DomainRetentionDays,
		"seal_details", p.sealDetailsOn,
	)

	p.eventsLost = env.EventsLost
	p.readLevels = env.ReadAuditLevels
	p.buffer = make(chan queuedAuditEvent, p.config.bufferSize())
	return nil
}

// RegisterRoutes registers HTTP routes for querying audit events.
func (p *Plugin) RegisterRoutes(mux plugin.Router) error {
	if mux == nil {
		return fmt.Errorf("audit-log: nil mux")
	}
	mux.HandleFunc("GET /audit/events", p.handleQueryEvents)
	mux.HandleFunc("GET /audit/export", p.handleExport)
	mux.HandleFunc("GET /audit/verify", p.handleVerify)
	return nil
}
