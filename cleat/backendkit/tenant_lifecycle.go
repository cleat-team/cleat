package backendkit

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// ErrNoAuditDisposition indicates that the caller must choose an audit disposition before dropping a tenant.
var ErrNoAuditDisposition = errors.New("backendkit: audit disposition required")

// AuditDisposition records the caller's choice about audit loss for a tenant drop.
// Use AcceptAuditLoss or ExpectAudit to make that choice explicitly.
type AuditDisposition struct {
	acceptLoss   bool
	checked      bool
	incarnation  int64
	expectHeader string
	expectErr    error
}

// AcceptAuditLoss records the owner's acceptance of possible audit loss for a drop,
// including records appended after the sampled head.
func AcceptAuditLoss() AuditDisposition {
	return AuditDisposition{acceptLoss: true}
}

// SuspendTenantReply reports the tenant's status after suspension.
type SuspendTenantReply struct {
	TenantID  string `json:"tenant_id"`
	Suspended bool   `json:"suspended"`
}

// TenantDropPlan reports the rows a drop would remove, the tables it would retain,
// and the total and internal counts of unsettled runs.
type TenantDropPlan struct {
	Incarnation *int64 `json:"incarnation,omitempty"`
	TenantID    string `json:"tenant_id"`
	Name        string `json:"name"`
	Suspended   bool   `json:"suspended"`
	// Fence is the tenant's drain fence and Now the database's clock when the plan was read. Older workers
	// omit both, which decodes as nil rather than as a zero fence or a zero time.
	Fence         *int64     `json:"fence"`
	Now           *time.Time `json:"now"`
	UnsettledRuns int64      `json:"unsettled_runs"`
	// UnsettledInternalRuns counts unsettled runs whose exact definition version has internal exposure.
	// Older workers omit this field.
	UnsettledInternalRuns *int64                    `json:"unsettled_internal_runs,omitempty"`
	Tables                []TenantDropRowCount      `json:"tables"`
	TotalRows             int64                     `json:"total_rows"`
	PluginTables          []TenantDropRowCount      `json:"plugin_tables,omitempty"`
	UncountedPluginTables []string                  `json:"uncounted_plugin_tables,omitempty"`
	SkippedPluginTables   []string                  `json:"skipped_plugin_tables,omitempty"`
	Retained              []TenantDropRetainedTable `json:"retained"`
}

// TenantDropRowCount gives the row count for a table, including zero for a counted empty table.
type TenantDropRowCount struct {
	Table string `json:"table"`
	Rows  int64  `json:"rows"`
}

// TenantDropRetainedTable names a table kept by the drop and the reason it is retained.
type TenantDropRetainedTable struct {
	Table  string `json:"table"`
	Reason string `json:"reason"`
}

// AuditChainHead gives the sequence and hash returned by the worker for an audit stream.
type AuditChainHead struct {
	Seq  int64  `json:"seq"`
	Hash string `json:"hash"`
}

// AuditChain describes the compared head and row count for a schema and stream.
type AuditChain struct {
	Schema string `json:"schema"`
	Stream string `json:"stream"`
	Seq    int64  `json:"seq"`
	Hash   string `json:"hash"`
	Events int64  `json:"events"`
}

// DropTenantReply describes the drop and carries the two independently nullable audit heads.
type DropTenantReply struct {
	Incarnation        *int64          `json:"incarnation,omitempty"`
	AuditChains        []AuditChain    `json:"audit_chains,omitempty"`
	AuditExpectation   string          `json:"audit_expectation,omitempty"`
	AuditUnchainedLoss int64           `json:"audit_unchained_loss,omitempty"`
	TenantID           string          `json:"tenant_id"`
	Dropped            bool            `json:"dropped"`
	AlreadyDropped     bool            `json:"already_dropped"`
	DroppedAt          string          `json:"dropped_at"`
	DroppedBy          string          `json:"dropped_by"`
	AuditChain         *AuditChainHead `json:"audit_chain"`
	AuditDomainChain   *AuditChainHead `json:"audit_domain_chain"`
}

// SuspendTenant suspends the tenant identified by its canonical UUID.
func (p *Provisioner) SuspendTenant(ctx context.Context, id string) (SuspendTenantReply, error) {
	path := "/api/admin/tenants/" + url.PathEscape(id) + "/suspend"
	var reply SuspendTenantReply
	if err := p.c.doJSON(ctx, "suspend tenant", http.MethodPost, path, nil, nil, &reply); err != nil {
		return SuspendTenantReply{}, err
	}
	return reply, nil
}

// DropPlan reads the drop plan for the tenant identified by its canonical UUID.
func (p *Provisioner) DropPlan(ctx context.Context, id string) (TenantDropPlan, error) {
	path := "/api/admin/tenants/" + url.PathEscape(id) + "/drop-plan"
	var reply TenantDropPlan
	if err := p.c.doJSON(ctx, "plan tenant drop", http.MethodGet, path, nil, nil, &reply); err != nil {
		return TenantDropPlan{}, err
	}
	return reply, nil
}

// DropTenant drops a tenant identified by its canonical UUID. The returned heads
// let the operator compare the end of each audit stream with the export.
//
// The operator must establish co-location using evidence covering current and past
// workers, plugin databases, and other shards listed alongside this database in
// current and past shards files, confirming that none of those other databases
// holds the tenant's rows, and missing history means co-location is unestablished.
// The operator must export the audit trail before dropping the tenant, and this
// helper can verify neither the export nor co-location.
//
// Calling AcceptAuditLoss records the owner's acceptance of possible audit loss
// for this drop, including records appended after the sampled head.
// Workers without S5k ignore the audit-loss header.
//
// Use ExpectAudit or AcceptAuditLoss().ForPlan to bind the call to a plan's
// incarnation. Those dispositions require the worker's checked drop route.
func (p *Provisioner) DropTenant(ctx context.Context, id string, d AuditDisposition) (DropTenantReply, error) {
	if !d.acceptLoss && !d.checked {
		return DropTenantReply{}, ErrNoAuditDisposition
	}
	path := "/api/admin/tenants/" + url.PathEscape(id)
	headers := http.Header{}
	headers.Set("X-Confirm", id)
	if d.acceptLoss {
		headers.Set("X-Audit-Loss", "accepted")
	}
	if d.checked {
		if d.incarnation <= 0 {
			return DropTenantReply{}, ErrCheckedDropUnavailable
		}
		if d.expectErr != nil {
			return DropTenantReply{}, d.expectErr
		}
		headers.Set("X-Tenant-Incarnation", strconv.FormatInt(d.incarnation, 10))
		if !d.acceptLoss {
			headers.Set("X-Audit-Expect", d.expectHeader)
		}
		return p.dropChecked(ctx, path+"/drop-checked", headers)
	}
	var reply DropTenantReply
	if err := p.c.doJSON(ctx, "drop tenant", http.MethodDelete, path, headers, nil, &reply); err != nil {
		return DropTenantReply{}, err
	}
	return reply, nil
}
