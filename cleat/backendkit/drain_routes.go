package backendkit

// The guarded wire calls of the S5 drain and the classifiers that read their replies (cleat#3552, design Q5).
//
// Every call here returns the reply, never an error for a status: the status, the `guarded` flag and the `detail` are
// data the drain acts on, and a worker that has no such route answers an ordinary 404 that only the ABSENCE of
// `guarded` tells from a real one. An error comes back only when no reply was read (a transport or request-build
// failure). No call retries.
//
// The wire shapes are the merged server's, not the design's prose: cancel-guarded (cmd/cleat-worker/server.go,
// handleCancelGuarded), set-enabled-guarded (handleSetScheduleEnabledGuarded, plugins/scheduler/routes.go), the three
// drained tenant routes (api_admin_suspend.go, api_admin_drop.go) and the listing header (plugin.SchedulesGuardedHeader).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

const (
	// drainIncarnationHeader is the header a key probe and every guarded reply carry when the key resolved to an
	// incarnation (cmd/cleat-worker/guarded_incarnation.go).
	drainIncarnationHeader = "X-Cleat-Tenant-Incarnation"
	// drainSchedulesGuardedHeader is what an authoritative schedule listing carries (plugin.SchedulesGuardedHeader).
	drainSchedulesGuardedHeader = plugin.SchedulesGuardedHeader
	// drainReplyBodyLimit bounds what one reply is read to. A 1000-row run page is well under it.
	drainReplyBodyLimit = 16 << 20
	// drainRunPageLimit is the page size asked for; the server caps it (1000 at the merged server), and the paging
	// advances by the rows actually received, so a smaller cap still pages correctly.
	drainRunPageLimit = 1000
	// drainGate403Body is the old allow-list's body (auth/operator_middleware.go): the gate's 403, as opposed to any
	// other 403.
	drainGate403Body = `{"error":"this operator key's scope does not allow this route"}`
)

// drainRaw is one reply as it came: no classification, the whole body.
type drainRaw struct {
	Status int
	Header http.Header
	Body   []byte
}

// drainSend is the one raw sender. doJSON turns every non-2xx into an *UpstreamStatusError and keeps 4096 body bytes,
// which would hide the status, `guarded` and `detail` the drain needs on every status. It returns an error only for a
// request-build or transport failure. Accept: application/json makes a plugin path nothing claims answer apiAware404's
// JSON 404, not the single-page app.
func (c *Client) drainSend(ctx context.Context, method, path string, h http.Header, body []byte) (drainRaw, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return drainRaw{}, fmt.Errorf("create request: %w", err)
	}
	for name, values := range h {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	plugin.SetTraceparentFromContext(ctx, req)
	resp, err := c.send(c.HTTPClient, req)
	if err != nil {
		return drainRaw{}, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, drainReplyBodyLimit))
	if err != nil {
		return drainRaw{}, fmt.Errorf("read response: %w", err)
	}
	return drainRaw{Status: resp.StatusCode, Header: resp.Header, Body: b}, nil
}

// GuardedReply is a guarded route's reply, whatever its status.
//
// Guarded is true only when the body is a JSON object whose `guarded` key is the boolean true (design :2401-2403).
// A reply without it is UNGUARDED whatever its status: an older worker's answer, nothing written. Detail is the
// body's `detail` string. KeyIncarnation is X-Cleat-Tenant-Incarnation, nil when absent or not a positive integer.
// Unsettled is the body's `unsettled` count of an unsettled_runs refusal.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type GuardedReply struct {
	Status         int
	Guarded        bool
	Detail         string
	KeyIncarnation *int64
	Unsettled      *int64
	Body           []byte
}

// decodeGuarded is the one function that decides guarded from unguarded. A body that is not a JSON object, a missing
// key, `"true"` as a string and `1` are all unguarded.
func decodeGuarded(raw drainRaw) GuardedReply {
	r := GuardedReply{Status: raw.Status, Body: raw.Body}
	if n := drainParseIncarnation(raw.Header.Get(drainIncarnationHeader)); n > 0 {
		r.KeyIncarnation = &n
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw.Body, &keys); err != nil || keys == nil {
		return r
	}
	r.Guarded = string(bytes.TrimSpace(keys["guarded"])) == "true"
	var detail string
	if json.Unmarshal(keys["detail"], &detail) == nil {
		r.Detail = detail
	}
	var n int64
	if v, ok := keys["unsettled"]; ok && json.Unmarshal(v, &n) == nil {
		r.Unsettled = &n
	}
	return r
}

// DetailErr maps a guarded reply's detail to its sentinel (tenant_id_dropped, not_suspended, unsettled_runs,
// fence_moved) and returns nil for any other, and for every reply without `guarded`: an unguarded reply says nothing.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (r GuardedReply) DetailErr() error {
	if !r.Guarded {
		return nil
	}
	switch r.Detail {
	case "tenant_id_dropped":
		return ErrTenantIDDropped
	case "not_suspended":
		return ErrNotSuspended
	case "unsettled_runs":
		return ErrUnsettledRuns
	case "fence_moved":
		return ErrFenceMoved
	}
	return nil
}

// refusalKind is the guarded-write refusal rule's classification (design :881-895).
type refusalKind int

const (
	refusalNone            refusalKind = iota
	refusalMoved                       // guarded 409 incarnation_moved
	refusalUnauthenticated             // guarded 403 incarnation_unauthenticated
	refusalLockUnavailable             // guarded 501 incarnation_lock_unavailable
)

// guardedRefusal classifies a reply by the guarded-write refusal rule. A reply without `guarded` is never a refusal.
func guardedRefusal(r GuardedReply) refusalKind {
	if !r.Guarded {
		return refusalNone
	}
	switch {
	case r.Status == http.StatusConflict && r.Detail == "incarnation_moved":
		return refusalMoved
	case r.Status == http.StatusForbidden && r.Detail == "incarnation_unauthenticated":
		return refusalUnauthenticated
	case r.Status == http.StatusNotImplemented && r.Detail == "incarnation_lock_unavailable":
		return refusalLockUnavailable
	}
	return refusalNone
}

// drainedGate501 reports the provisioner gate's 501 on a drain route (design :2592-2593, cause 4): a sharded worker or
// MySQL, or a provisioner without the drained routes. Both handlers write it THROUGH the guarded writer, so it may
// carry `guarded: true`, and it has no `detail`, which is what tells it from the guarded 501 incarnation_lock_unavailable
// that cause 5 counts. The test is therefore the status and the absent lock detail, not `guarded`.
func drainedGate501(r GuardedReply) bool {
	return r.Status == http.StatusNotImplemented && r.Detail != "incarnation_lock_unavailable"
}

// drained403 is step 3's three-part rule for a 403 on a drain route (design, phase B). It reports gate = true (an older
// worker's allow-list refusing the route: the caller counts cause 4) only when all three hold: the reply has no
// `guarded`; its body is exactly the gate's (http.Error writes it with a trailing newline, which is trimmed); and the
// same round's drop-plan answered 200. Any other 403 is ErrDrainForbidden. A reply that is not a 403 is (false, nil).
func drained403(r GuardedReply, planAnswered200 bool) (gate bool, err error) {
	if r.Status != http.StatusForbidden {
		return false, nil
	}
	if !r.Guarded && planAnswered200 && string(bytes.TrimSuffix(r.Body, []byte("\n"))) == drainGate403Body {
		return true, nil
	}
	return false, ErrDrainForbidden
}

// drainPlan is one drop-plan read. Status is the HTTP status: 200 carries the plan; 404 (gone), 501 (the gate) and
// 403 carry nothing else and are the caller's to map. Current is true only for a reply carrying `now` and a positive
// integer `incarnation` (design :823-826); Inc is that incarnation.
type drainPlan struct {
	Status  int
	Plan    TenantDropPlan
	Inc     int64
	Current bool
}

// readDrainPlan reads GET …/drop-plan with pc, the provision-scoped client. The existing DropPlan cannot be used: its
// `Incarnation *int64` makes the decoder fail on `"incarnation":"x"`, which case (s1) must read as legacy. The
// incarnation is therefore decoded as raw JSON, and anything that is not a positive integer literal is legacy.
// A reply that is not 200/404/403/501 and not 2xx is an *UpstreamStatusError.
func readDrainPlan(ctx context.Context, pc *Client, id string) (drainPlan, error) {
	raw, err := pc.drainSend(ctx, http.MethodGet, "/api/admin/tenants/"+url.PathEscape(id)+"/drop-plan", nil, nil)
	if err != nil {
		return drainPlan{}, err
	}
	switch {
	case raw.Status == http.StatusNotFound, raw.Status == http.StatusNotImplemented, raw.Status == http.StatusForbidden:
		return drainPlan{Status: raw.Status}, nil
	case raw.Status < 200 || raw.Status > 299:
		return drainPlan{}, &UpstreamStatusError{Status: raw.Status, Body: truncateBody(raw.Body)}
	}
	var wire struct {
		TenantDropPlan
		// The outer field must carry the JSON name itself: without the tag it is named "Incarnation", and the embedded
		// *int64 tagged "incarnation" is the one the decoder fills (and fails on "x").
		Incarnation json.RawMessage `json:"incarnation"`
	}
	if err := json.Unmarshal(raw.Body, &wire); err != nil {
		return drainPlan{}, fmt.Errorf("decode drop-plan: %w", err)
	}
	pl := drainPlan{Status: raw.Status, Plan: wire.TenantDropPlan}
	if n, err := strconv.ParseInt(string(bytes.TrimSpace(wire.Incarnation)), 10, 64); err == nil && n > 0 && pl.Plan.Now != nil {
		pl.Inc, pl.Current = n, true
		pl.Plan.Incarnation = &n
	}
	return pl, nil
}

func truncateBody(b []byte) []byte {
	if len(b) > doRequestErrorBodyLimit {
		return b[:doRequestErrorBodyLimit]
	}
	return b
}

// drainProbe is step -1's key probe: GET /api/keys with the tenant's own key. A 200 returns the reply's headers
// (X-Cleat-Tenant-Incarnation, or its absence); every other status is an error as tenantKeyRequest makes it: 403 and
// 501 wrap ErrKeyManagementUnavailable, the rest are an *UpstreamStatusError.
func drainProbe(ctx context.Context, c *Client) (http.Header, error) {
	raw, err := c.drainSend(ctx, http.MethodGet, "/api/keys", nil, nil)
	if err != nil {
		return nil, err
	}
	if raw.Status != http.StatusOK {
		err := error(&UpstreamStatusError{Status: raw.Status, Body: truncateBody(raw.Body)})
		if raw.Status == http.StatusForbidden || raw.Status == http.StatusNotImplemented {
			err = fmt.Errorf("%w: %w", ErrKeyManagementUnavailable, err)
		}
		return nil, err
	}
	return raw.Header, nil
}

// CancelGuardedOptions is CancelGuarded's request.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type CancelGuardedOptions struct {
	// Preemptive asks for the pre-emptive cancel, as CancelWorkflow's does.
	Preemptive bool
	// Incarnation is the tenant incarnation the caller believes it is writing to; the server compares it under the
	// tenant-row lock. It must be positive.
	Incarnation int64
}

// CancelGuarded sends POST /api/workflows/{id}/cancel-guarded with {"preemptive": P, "incarnation": I}. It sits beside
// CancelWorkflow and never sends the unguarded /cancel. The reply is returned whatever its status; see GuardedReply.
// An incarnation that is not positive is refused before anything is sent.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (c *Client) CancelGuarded(ctx context.Context, id string, o CancelGuardedOptions) (GuardedReply, error) {
	if o.Incarnation <= 0 {
		return GuardedReply{}, fmt.Errorf("%w: cancel-guarded needs a positive incarnation", ErrInvalidDrainOptions)
	}
	body, _ := json.Marshal(struct {
		Preemptive  bool  `json:"preemptive"`
		Incarnation int64 `json:"incarnation"`
	}{o.Preemptive, o.Incarnation})
	raw, err := c.drainSend(ctx, http.MethodPost, "/api/workflows/"+url.PathEscape(id)+"/cancel-guarded", nil, body)
	if err != nil {
		return GuardedReply{}, fmt.Errorf("cancel guarded: %w", err)
	}
	return decodeGuarded(raw), nil
}

// DrainedReply is a drained tenant route's reply. The body fields are set only on a guarded 200.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type DrainedReply struct {
	GuardedReply
	TenantID    string
	Suspended   bool
	Fence       *int64
	Incarnation *int64
}

// drainedBody is the one encoder of suspend-drained's and drop-drained's body. It is a pure function of the
// Authorization: not_after is RFC 3339 with nanoseconds in UTC, `fence` is omitted when nil (and present, even as 0,
// otherwise), `incarnation` is always present. A resend built from a recorded Authorization is therefore
// byte-identical to the first send for as long as the app's record keeps the time it was given. A store that keeps
// less precision than a nanosecond (a PostgreSQL timestamptz keeps microseconds) moves not_after EARLIER, which is the
// safe direction: the resend can only be refused as expired.
func drainedBody(a Authorization) []byte {
	b, _ := json.Marshal(struct {
		NotAfter    string `json:"not_after"`
		Fence       *int64 `json:"fence,omitempty"`
		Incarnation int64  `json:"incarnation"`
	}{a.NotAfter.UTC().Format(time.RFC3339Nano), a.Fence, a.Incarnation})
	return b
}

// SuspendTenantDrained is the fenced suspend: POST /api/admin/tenants/{id}/suspend-drained with
// {not_after, fence?, incarnation}. It suspends only a tenant with no unsettled run, counted under the tenant row's
// lock, and only while the request still describes it. The reply is returned whatever its status. Read
// DrainedReply.Detail (DetailErr) for fence_moved, request_expired, incarnation_moved, fence_required and
// unsettled_runs (with Unsettled). The caller checkpoints the Authorization first; this call never does.
//
// The guarded drain's own steps call sendSuspendDrained with the provision-scoped `base`, so the plan read and the
// send use one key (the same-key rule for a gate 403). This method sends with the Provisioner's client, so a caller
// outside the drain must build the Provisioner on that same client: NewProvisioner(base).
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (p *Provisioner) SuspendTenantDrained(ctx context.Context, id string, a Authorization) (DrainedReply, error) {
	return sendSuspendDrained(ctx, p.c, id, a)
}

// sendSuspendDrained sends POST …/suspend-drained with pc, the provision-scoped client, as sendDropDrained does for
// drop-drained. The drain's steps call it with `base` rather than through a Provisioner, so no drained send can leave
// the key the plan read used.
func sendSuspendDrained(ctx context.Context, pc *Client, id string, a Authorization) (DrainedReply, error) {
	raw, err := pc.drainSend(ctx, http.MethodPost, "/api/admin/tenants/"+url.PathEscape(id)+"/suspend-drained", nil, drainedBody(a))
	if err != nil {
		return DrainedReply{}, fmt.Errorf("suspend tenant drained: %w", err)
	}
	reply := DrainedReply{GuardedReply: decodeGuarded(raw)}
	if reply.Guarded && raw.Status == http.StatusOK {
		var wire struct {
			TenantID    string `json:"tenant_id"`
			Suspended   bool   `json:"suspended"`
			Fence       *int64 `json:"fence"`
			Incarnation *int64 `json:"incarnation"`
		}
		if json.Unmarshal(raw.Body, &wire) == nil {
			reply.TenantID, reply.Suspended, reply.Fence, reply.Incarnation = wire.TenantID, wire.Suspended, wire.Fence, wire.Incarnation
		}
	}
	return reply, nil
}

// dropDrainedReply is the drop-drained sender's result. Reply and Heads are set only on a guarded 200 that decoded;
// Heads is then non-nil, with each of Audit and Domain nil where the worker sent null.
type dropDrainedReply struct {
	GuardedReply
	Reply DropTenantReply
	Heads *AuditHeads
}

// sendDropDrained sends POST …/drop-drained with pc, the provision-scoped client. The body is drainedBody(a). The
// headers, on every send and on droppedResult's resend alike, are X-Confirm: <id> and X-Audit-Loss: accepted, and never
// X-Tenant-Incarnation (the handler answers 400 to it: the incarnation is in the body) or X-Audit-Expect. The handler
// answers 400 audit_disposition_required unless exactly one disposition is present, and DropTenantDrained's signature
// has no parameter for an expectation, so accepted-loss is the only disposition the helper can carry: it records that
// the sender accepts D-E's loss between the operator's export and the drop.
//
// X-Confirm must equal the tenant's canonical lowercase UUID, which is the id the caller gives; a non-canonical id
// is answered 400 by the server, not silently missed.
func sendDropDrained(ctx context.Context, pc *Client, id string, a Authorization) (dropDrainedReply, error) {
	h := http.Header{}
	h.Set("X-Confirm", id)
	h.Set("X-Audit-Loss", "accepted")
	raw, err := pc.drainSend(ctx, http.MethodPost, "/api/admin/tenants/"+url.PathEscape(id)+"/drop-drained", h, drainedBody(a))
	if err != nil {
		return dropDrainedReply{}, fmt.Errorf("drop tenant drained: %w", err)
	}
	reply := dropDrainedReply{GuardedReply: decodeGuarded(raw)}
	if reply.Guarded && raw.Status == http.StatusOK && json.Unmarshal(raw.Body, &reply.Reply) == nil {
		reply.Heads = &AuditHeads{Audit: reply.Reply.AuditChain, Domain: reply.Reply.AuditDomainChain}
	}
	return reply, nil
}

// SetScheduleEnabledGuarded sends the guarded schedule write for ref: core POST /api/schedules/{name}/set-enabled-guarded
// or plugin POST /schedules/{id}/set-enabled-guarded, body {"enabled": E, "incarnation": I}. It never sends the
// unguarded enable, disable or PUT. An unknown Kind, or an incarnation that is not positive, is an error and sends
// nothing. The reply is returned whatever its status: a plugin-absent 404 (no scheduler plugin) is a JSON 404 without
// `guarded`, and the caller's rule for it is its own. The client must be the tenant's.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (c *Client) SetScheduleEnabledGuarded(ctx context.Context, ref ScheduleRef, enabled bool, inc int64) (GuardedReply, error) {
	var path string
	switch ref.Kind {
	case ScheduleKindCore:
		path = "/api/schedules/" + url.PathEscape(ref.ID) + "/set-enabled-guarded"
	case ScheduleKindPlugin:
		path = "/schedules/" + url.PathEscape(ref.ID) + "/set-enabled-guarded"
	default:
		return GuardedReply{}, fmt.Errorf("%w: unknown schedule kind %q", ErrInvalidDrainOptions, ref.Kind)
	}
	if inc <= 0 {
		return GuardedReply{}, fmt.Errorf("%w: set-enabled-guarded needs a positive incarnation", ErrInvalidDrainOptions)
	}
	body, _ := json.Marshal(struct {
		Enabled     bool  `json:"enabled"`
		Incarnation int64 `json:"incarnation"`
	}{enabled, inc})
	raw, err := c.drainSend(ctx, http.MethodPost, path, nil, body)
	if err != nil {
		return GuardedReply{}, fmt.Errorf("set schedule enabled guarded: %w", err)
	}
	return decodeGuarded(raw), nil
}

// errListingNotJSON is a 200 listing whose body is not a JSON array (case (i): the worker's single-page app answering
// a plugin path nothing claims). It stops the drain: nothing can be concluded from it.
var errListingNotJSON = errors.New("backendkit: schedule listing is not a JSON array")

// ScheduleListing is one enabled-schedules listing with its authority verdict. Authoritative is true only on a 200
// carrying X-Cleat-Schedules-Guarded: true, exactly: only then may an empty Refs be taken as "none enabled" (rule 2).
// Status is the HTTP status. A listing that is not authoritative carries no usable Refs.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type ScheduleListing struct {
	Refs          []ScheduleRef
	Authoritative bool
	Status        int
}

// EnabledSchedules lists the tenant's ENABLED schedules of kind ScheduleKindCore (GET /api/schedules; enabled means
// `disabled_at` is absent or null) or ScheduleKindPlugin (GET /schedules; enabled means `enabled: true`). The client
// must be the tenant's.
//
//   - 200 whose body is a JSON array → the refs; authoritative iff the header is exactly "true".
//   - 200 whose body is not a JSON array (HTML) → errListingNotJSON.
//   - a plugin 404 whose body is the JSON {"error":"not found"} (apiAware404: no scheduler plugin) → no refs, not
//     authoritative, nil error. Any other 404 (a plugin 404 that is not that body, the core listing's 404) is the
//     *UpstreamStatusError below.
//   - 5xx → not authoritative, nil error.
//   - 401, 403 and any other 4xx → *UpstreamStatusError, so the caller applies the reload rule.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (c *Client) EnabledSchedules(ctx context.Context, kind string) (ScheduleListing, error) {
	var path string
	switch kind {
	case ScheduleKindCore:
		path = "/api/schedules"
	case ScheduleKindPlugin:
		path = "/schedules"
	default:
		return ScheduleListing{}, fmt.Errorf("%w: unknown schedule kind %q", ErrInvalidDrainOptions, kind)
	}
	raw, err := c.drainSend(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return ScheduleListing{}, fmt.Errorf("list schedules: %w", err)
	}
	out := ScheduleListing{Status: raw.Status}
	switch {
	case raw.Status == http.StatusOK:
		refs, err := decodeScheduleRefs(kind, raw.Body)
		if err != nil {
			return out, err
		}
		out.Refs = refs
		out.Authoritative = raw.Header.Get(drainSchedulesGuardedHeader) == "true"
		return out, nil
	case raw.Status == http.StatusNotFound && kind == ScheduleKindPlugin && isPluginAbsent404(raw.Body):
		return out, nil
	case raw.Status >= 500:
		return out, nil
	}
	return out, &UpstreamStatusError{Status: raw.Status, Body: truncateBody(raw.Body)}
}

func isPluginAbsent404(body []byte) bool {
	var v struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &v) == nil && v.Error == "not found"
}

func decodeScheduleRefs(kind string, body []byte) ([]ScheduleRef, error) {
	if t := bytes.TrimSpace(body); len(t) == 0 || t[0] != '[' {
		return nil, errListingNotJSON
	}
	var refs []ScheduleRef
	if kind == ScheduleKindCore {
		var rows []struct {
			Name       string          `json:"name"`
			DisabledAt json.RawMessage `json:"disabled_at"`
		}
		if err := json.Unmarshal(body, &rows); err != nil {
			return nil, fmt.Errorf("%w: %v", errListingNotJSON, err)
		}
		for _, r := range rows {
			if d := string(bytes.TrimSpace(r.DisabledAt)); d == "" || d == "null" {
				refs = append(refs, ScheduleRef{Kind: ScheduleKindCore, ID: r.Name})
			}
		}
		return refs, nil
	}
	var rows []struct {
		ID      string `json:"id"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, fmt.Errorf("%w: %v", errListingNotJSON, err)
	}
	for _, r := range rows {
		if r.Enabled {
			refs = append(refs, ScheduleRef{Kind: ScheduleKindPlugin, ID: r.ID})
		}
	}
	return refs, nil
}

// RunPage is every run a status listing returned, across pages. Total is the server's X-Total-Count.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type RunPage struct {
	Runs  []RunRef
	Total int
}

// ListRunsByStatus reads every page of GET /api/workflows?status=S. The page size asked for is 1000 and the offset
// advances by the rows actually received, so a server cap of 100 still pages correctly. It stops when the rows read
// reach X-Total-Count, or on an empty page (a run settled mid-listing). A 200 without a numeric X-Total-Count is an
// error; any other non-200 is an *UpstreamStatusError. The set of statuses that count as unsettled is the caller's.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (c *Client) ListRunsByStatus(ctx context.Context, status string) (RunPage, error) {
	var page RunPage
	for {
		q := url.Values{"status": {status}, "limit": {strconv.Itoa(drainRunPageLimit)}, "offset": {strconv.Itoa(len(page.Runs))}}
		raw, err := c.drainSend(ctx, http.MethodGet, "/api/workflows?"+q.Encode(), nil, nil)
		if err != nil {
			return RunPage{}, fmt.Errorf("list runs: %w", err)
		}
		if raw.Status != http.StatusOK {
			return RunPage{}, &UpstreamStatusError{Status: raw.Status, Body: truncateBody(raw.Body)}
		}
		total, err := strconv.Atoi(strings.TrimSpace(raw.Header.Get("X-Total-Count")))
		if err != nil || total < 0 {
			return RunPage{}, errors.New("backendkit: run listing carries no numeric X-Total-Count")
		}
		var rows []RunRef
		var wire []struct {
			ID      string `json:"id"`
			Status  string `json:"status"`
			DefName string `json:"def_name"`
		}
		if err := json.Unmarshal(raw.Body, &wire); err != nil {
			return RunPage{}, fmt.Errorf("decode run listing: %w", err)
		}
		for _, w := range wire {
			rows = append(rows, RunRef{ID: w.ID, Status: w.Status, DefName: w.DefName})
		}
		page.Total = total
		if len(rows) == 0 {
			return page, nil
		}
		page.Runs = append(page.Runs, rows...)
		if len(page.Runs) >= total {
			return page, nil
		}
	}
}
