package backendkit

// The tenant-key routes of the S5 fake worker (index in drain_fake_test.go): cancel and cancel-guarded,
// the run listing, the key listing, both schedule listings and writes. Wire shapes are the merged
// server's (READ, e229a0c24): cmd/cleat-worker/server.go handleCancelGuarded and
// handleSetScheduleEnabledGuarded, guarded_incarnation.go, plugins/scheduler/routes.go.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

const fwIncarnationHeader = "X-Cleat-Tenant-Incarnation"

// fwSchedulesGuardedHeader is plugin.SchedulesGuardedHeader.
const fwSchedulesGuardedHeader = "X-Cleat-Schedules-Guarded"

// withIncarnation is setTenantIncarnationHeader: the incarnation the key resolved to, never a later read of
// the tenant row. A resolver that reports none (KeysLegacyNoHeader) sets nothing.
func (fw *fakeWorker) withIncarnation(q *fwReq, r *fwResp) *fwResp {
	if q.key != nil && q.key.kind == fwKindTenant && !fw.o.KeysLegacyNoHeader {
		r.H(fwIncarnationHeader, strconv.FormatInt(q.key.incarnation, 10))
	}
	return r
}

// guardedReply is a reply of a guarded tenant route: `guarded` and the incarnation header.
func (fw *fakeWorker) guardedReply(q *fwReq, r *fwResp) *fwResp {
	r.guarded = true
	return fw.withIncarnation(q, r)
}

func fwGuardedErr(status int, msg, detail string) *fwResp {
	return fwObj(status, "error", msg, "detail", detail)
}

// guardIncarnation is guardIncarnation (guarded_incarnation.go): 403 when the key names no incarnation,
// 409 when the key and the body name different ones. It returns Ia.
func (fw *fakeWorker) guardIncarnation(q *fwReq, requested int64) (int64, *fwResp) {
	if fw.o.KeysLegacyNoHeader || q.key.kind != fwKindTenant {
		return 0, fw.guardedReply(q, fwGuardedErr(http.StatusForbidden,
			"the request's key does not name its tenant's incarnation, so a guarded write cannot be made", "incarnation_unauthenticated"))
	}
	if q.key.incarnation != requested {
		return 0, fw.guardedReply(q, fwGuardedErr(http.StatusConflict,
			"the request's incarnation is not the one its key authenticated as", "incarnation_moved"))
	}
	return q.key.incarnation, nil
}

// tenantAtLocked is the locked compare of Ia with the tenant row: absent or another incarnation is
// incarnation_moved.
func (fw *fakeWorker) tenantAtLocked(tid string, ia int64) (*fwTenant, *fwResp) {
	t := fw.tenants[tid]
	if t == nil || t.incarnation != ia {
		return nil, fwGuardedErr(http.StatusConflict, "the tenant no longer has the incarnation this request authenticated as", "incarnation_moved")
	}
	return t, nil
}

// fwNoTenantTable is the 501 of a worker on a dialect with no tenant row to lock (server.go
// guardedNoTenantTable): a 501 WITHOUT `detail`, unlike incarnation_lock_unavailable's.
const fwNoTenantTable = "this dialect has no tenant row to lock, so a guarded write is not available"

var fwOldWorker404 = func() *fwResp { return fwErr(http.StatusNotFound, "not found") }

// ---- cancel-guarded and cancel ----

// ownedRunLocked is callerOwnsTarget then refuseIfInternalRun: a foreign, an internal and an absent run
// are one 404.
func (fw *fakeWorker) ownedRunLocked(q *fwReq) *fwRun {
	r := fw.runs[q.p1]
	if r == nil || r.tenant != q.key.tenant || r.internal {
		return nil
	}
	return r
}

func (fw *fakeWorker) rCancelGuarded(q *fwReq) (*fwResp, func() *fwResp) {
	if fw.o.OldWorker || fw.o.Mixed {
		n := fw.mixedCalls
		if fw.o.Mixed {
			fw.mixedCalls++
		}
		if fw.o.OldWorker || (n%2 == 0) != fw.o.MixedStartNew {
			return fwOldWorker404(), nil
		}
	}
	if fw.o.NoTenantTable {
		return fw.guardedReply(q, fwErr(http.StatusNotImplemented, fwNoTenantTable)), nil
	}
	if fw.o.LockUnavailable {
		return fw.guardedReply(q, fwGuardedErr(http.StatusNotImplemented, "this worker cannot take the tenant lock where the run is", "incarnation_lock_unavailable")), nil
	}
	bad400 := func(msg string) *fwResp { return fw.guardedReply(q, fwErr(http.StatusBadRequest, msg)) }
	if !q.isObj {
		return bad400("invalid request body: one JSON object expected"), nil
	}
	if v, ok := q.body["incarnation"]; !ok || string(bytes.TrimSpace(v)) == "null" {
		return bad400("incarnation is required"), nil
	}
	var body struct {
		Reason      string `json:"reason"`
		Preemptive  bool   `json:"preemptive"`
		Incarnation int64  `json:"incarnation"`
	}
	if err := fwDecodeStrict(q.raw, &body); err != nil {
		return bad400(`invalid request body: expected {"reason": <string>, "preemptive": <bool>, "incarnation": <integer>}`), nil
	}
	if body.Incarnation <= 0 {
		return bad400("incarnation is required and must be a positive integer"), nil
	}
	ia, bad := fw.guardIncarnation(q, body.Incarnation)
	if bad != nil {
		return bad, nil
	}
	if fw.ownedRunLocked(q) == nil {
		return fw.guardedReply(q, fwErr(http.StatusNotFound, "not found")), nil
	}
	return nil, func() *fwResp {
		t, moved := fw.tenantAtLocked(q.key.tenant, ia)
		if moved != nil {
			return fw.guardedReply(q, moved)
		}
		if t.suspended {
			return fw.guardedReply(q, fwGuardedErr(http.StatusConflict, "tenant is suspended", "tenant_suspended"))
		}
		r := fw.runs[q.p1]
		if r == nil || r.tenant != t.id || r.incarnation != ia {
			return fw.guardedReply(q, fwErr(http.StatusNotFound, "not found"))
		}
		if !fwUnsettled(r.status) {
			return fw.guardedReply(q, fwGuardedErr(http.StatusConflict, "workflow is already "+r.status, "state_conflict"))
		}
		if r.pendingTerminal != "" {
			// The refusal reads the MARKER, not the status (engine/db.go pgRefuseIfDeferPhase): a claimed
			// defer segment reads `running` and is refused too. The marker is left as it is.
			return fw.guardedReply(q, fwGuardedErr(http.StatusConflict, "workflow is in its defer phase", "defer_phase_in_progress"))
		}
		fw.markRunLocked(r, body.Preemptive)
		status := "cancellation_requested"
		if body.Preemptive {
			status = "cancelled"
		}
		return fw.guardedReply(q, fwObj(http.StatusOK, "status", status))
	}
}

// markRunLocked is one cancel of a run that is not settled, and it follows the two forms of the store:
//
//   - cooperative (`preemptive` absent or false; engine RequestCancellation*): only the lease's
//     cancellation flag is set. The status stays, no marker is written, and nothing settles until the guest
//     reads the flag, which this fake's guests never do.
//   - pre-emptive (engine CancelWorkflow*, preemptivelySettleTo): a run that owes a defer phase
//     (deferPhaseOwed: a claimable status AND defers) is marked and goes `terminating`; any other run
//     (no defers, or already `terminating`) takes the terminal status in one write, marker and lease
//     cleared. A `terminating` run reaches this only through the unguarded /cancel, because cancel-guarded
//     refuses on the marker first; that one write is the hazard the guard exists for (design 697).
func (fw *fakeWorker) markRunLocked(r *fwRun, preemptive bool) {
	if !preemptive {
		r.cancelRequested = true
		return
	}
	if fwClaimable(r.status) && r.owesDefers {
		r.status, r.pendingTerminal, r.markedAt, r.pollsSinceMark, r.assignedTo = "terminating", "cancelled", fw.Clock.Now(), 0, ""
		return
	}
	r.status, r.pendingTerminal, r.assignedTo = "cancelled", "", ""
}

// rCancel is the UNGUARDED /cancel (server.go handleCancel, CancelRequest{reason, preemptive}). Cooperative
// it changes neither status nor marker; pre-emptive it is markRunLocked's second form, which on a
// `terminating` run clears the marker (cutting its defers short) and on a claimed defer segment re-marks
// it with a new deadline, fencing out the worker running it.
func (fw *fakeWorker) rCancel(q *fwReq) (*fwResp, func() *fwResp) {
	if fw.ownedRunLocked(q) == nil {
		return fwErr(http.StatusNotFound, "not found"), nil
	}
	var body struct {
		Preemptive bool `json:"preemptive"`
	}
	_ = json.Unmarshal(q.raw, &body)
	return nil, func() *fwResp {
		r := fw.runs[q.p1]
		if r == nil || r.tenant != q.key.tenant {
			return fwErr(http.StatusNotFound, "not found")
		}
		if !fwUnsettled(r.status) {
			return fwObj(http.StatusConflict, "error", "workflow is already "+r.status, "detail", "state_conflict")
		}
		fw.markRunLocked(r, body.Preemptive)
		if body.Preemptive {
			return fwObj(http.StatusOK, "status", "cancelled")
		}
		return fwObj(http.StatusOK, "status", "cancellation_requested")
	}
}

// ---- the run listing (server.go handleListWorkflows) ----

func (fw *fakeWorker) rListWorkflows(q *fwReq) (*fwResp, func() *fwResp) {
	limit := 100
	if v, err := strconv.Atoi(q.query.Get("limit")); err == nil && v > 0 {
		limit = v
	}
	limit = min(limit, fw.o.PageCap)
	offset := 0
	if v, err := strconv.Atoi(q.query.Get("offset")); err == nil && v >= 0 {
		offset = v
	}
	status := q.query.Get("status")
	return nil, func() *fwResp {
		var rows []*fwRun
		for _, r := range fw.sortedRunsLocked() {
			if r.tenant == q.key.tenant && !r.internal && (status == "" || r.status == status) {
				rows = append(rows, r)
			}
		}
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].seq > rows[j].seq }) // newest first
		total := len(rows)
		rows = rows[min(offset, total):]
		rows = rows[:min(limit, len(rows))]
		out := make([]any, 0, len(rows))
		for _, r := range rows {
			out = append(out, map[string]any{"id": r.id, "def_name": r.defName, "def_version": 1, "min_version": 1, "status": r.status, "input": nil,
				"created_at": fakeClockEpoch.Add(time.Duration(r.seq) * time.Second).Format(time.RFC3339)})
		}
		return (&fwResp{status: http.StatusOK, val: out}).H("X-Total-Count", strconv.Itoa(total))
	}
}

// ---- keys (api_keys.go) ----

func (fw *fakeWorker) rKeys(q *fwReq) (*fwResp, func() *fwResp) {
	return nil, func() *fwResp {
		t := fw.tenants[q.key.tenant]
		if t == nil {
			return fwErr(http.StatusUnauthorized, "invalid or revoked API key")
		}
		if q.route == "keys-mint" {
			k := fw.newKeyLocked(fwKindTenant, "", t.id, t.incarnation, fwOriginHelper)
			// 201, {"key": {...}} with the secret inside it (MintKeyReplyWire, api_keys.go keyJSON), never cached.
			return (&fwResp{status: http.StatusCreated, obj: map[string]any{"key": map[string]any{
				"key_id": k.id, "description": "", "created_at": fw.Clock.Now().UTC().Format(time.RFC3339), "expires_at": nil,
				"disabled_at": nil, "provisional": false, "status": "active", "act_on_behalf": nil, "secret": k.secret,
			}}}).H("Cache-Control", "no-store")
		}
		keys := []any{}
		var ids []string
		for _, k := range fw.keys {
			if k.kind == fwKindTenant && k.tenant == t.id && k.incarnation == t.incarnation && !k.revoked {
				ids = append(ids, k.id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			keys = append(keys, map[string]any{"key_id": id, "description": "", "revoked": false})
		}
		resp := fwObj(http.StatusOK, "keys", keys, "live_only", q.query.Get("live") == "true").H("Cache-Control", "no-store")
		return fw.withIncarnation(q, resp)
	}
}

// ---- schedules ----

func (fw *fakeWorker) rScheduleListing(q *fwReq) (*fwResp, func() *fwResp) {
	plugin := q.route == "plugin-schedules"
	if plugin {
		switch {
		case fw.o.PluginAbsent:
			// apiAware404: no route claims the path, and a request carrying a cleat key gets the JSON 404.
			return fwErr(http.StatusNotFound, "not found"), nil
		case fw.o.PluginHTML200:
			return &fwResp{status: http.StatusOK, raw: []byte("<!doctype html><html><body>cleat</body></html>\n"), ctype: "text/html; charset=utf-8"}, nil
		case fw.o.Plugin500:
			return fwErr(http.StatusInternalServerError, "failed to list schedules"), nil
		}
	}
	return nil, func() *fwResp {
		fw.listings[q.route]++
		n := fw.listings[q.route]
		out := []any{}
		for _, s := range fw.scheds {
			// A listing shows only the schedules of the database its worker is bound to (W1: D1, W2: D2), the
			// same binding scheduleLocked writes under.
			if s.tenant != q.key.tenant || s.plugin != plugin || s.db != q.srv {
				continue
			}
			if plugin {
				out = append(out, map[string]any{"id": s.id, "name": s.name, "enabled": s.enabled, "cron": "* * * * *", "workflow_name": "w"})
				continue
			}
			row := map[string]any{"name": s.name, "tenant_id": s.tenant, "cron_expression": "* * * * *"}
			if !s.enabled {
				row["disabled_at"] = fakeClockEpoch.Format(time.RFC3339)
			}
			out = append(out, row)
		}
		resp := &fwResp{status: http.StatusOK, val: out}
		pick := fw.o.Script.CoreGuarded
		if plugin {
			pick = fw.o.Script.PluginGuarded
		}
		if pick != nil && pick(n) {
			resp.H(fwSchedulesGuardedHeader, "true")
		}
		return resp
	}
}

func (fw *fakeWorker) scheduleLocked(q *fwReq, plugin bool) *fwSchedule {
	for _, s := range fw.scheds {
		key := s.name
		if plugin {
			key = s.id
		}
		if key == q.p1 && s.plugin == plugin && s.tenant == q.key.tenant && s.db == q.srv {
			return s
		}
	}
	return nil
}

// rUnguardedSchedule serves the unguarded schedule writes: core enable/disable and plugin PUT, DELETE and
// trigger. A helper never sends one; they exist so the counter has something to count and so a drain that
// did send one has an effect to observe.
func (fw *fakeWorker) rUnguardedSchedule(q *fwReq) (*fwResp, func() *fwResp) {
	plugin := strings.HasPrefix(q.route, "plugin-")
	return nil, func() *fwResp {
		s := fw.scheduleLocked(q, plugin)
		if s == nil {
			return fwErr(http.StatusNotFound, "schedule not found")
		}
		switch q.route {
		case "core-enable", "core-disable":
			s.enabled = q.route == "core-enable"
			return fwObj(http.StatusOK, "status", map[bool]string{true: "enabled", false: "disabled"}[s.enabled])
		case "plugin-update":
			var body struct {
				Enabled *bool `json:"enabled"`
			}
			_ = json.Unmarshal(q.raw, &body)
			if body.Enabled != nil {
				s.enabled = *body.Enabled
			}
			return fwObj(http.StatusOK, "id", s.id, "enabled", s.enabled)
		case "plugin-delete":
			kept := fw.scheds[:0]
			for _, o := range fw.scheds {
				if o != s {
					kept = append(kept, o)
				}
			}
			fw.scheds = kept
			return fwObj(http.StatusOK, "status", "deleted")
		}
		if t := fw.tenants[s.tenant]; t != nil {
			fw.addRunLocked(t, fwRunSpec{Status: "ready"})
		}
		return fwObj(http.StatusOK, "status", "triggered", "schedule_id", s.id)
	}
}

// rSetEnabledGuarded serves both set-enabled-guarded routes: core POST /api/schedules/{name}/... and plugin
// POST /schedules/{id}/... (server.go handleSetScheduleEnabledGuarded; plugins/scheduler/routes.go
// handleSetEnabledGuarded). Order, nothing past a refusal has run: the old-worker 404, the lock 501, the
// body 400, the incarnation 403 and early 409, then the locked compare, the existence read and the write.
func (fw *fakeWorker) rSetEnabledGuarded(q *fwReq) (*fwResp, func() *fwResp) {
	plugin := q.route == "plugin-set-enabled-guarded"
	if fw.o.OldWorkerSchedules || (plugin && fw.o.PluginAbsent) {
		return fwOldWorker404(), nil
	}
	if !plugin && fw.o.NoTenantTable {
		return fw.guardedReply(q, fwErr(http.StatusNotImplemented, fwNoTenantTable)), nil
	}
	if (!plugin && fw.o.LockUnavailable) || (plugin && fw.o.PluginLockUnavailable) {
		return fw.guardedReply(q, fwGuardedErr(http.StatusNotImplemented, "this worker cannot take the tenant lock where the schedules are written", "incarnation_lock_unavailable")), nil
	}
	if plugin {
		id, ok := fwParseUUID(q.p1) // uuid.Parse: any case; the store keys on the canonical text
		if !ok {
			return fw.guardedReply(q, fwErr(http.StatusBadRequest, "invalid schedule id")), nil
		}
		q.p1 = id
	}
	bad400 := func(msg string) *fwResp { return fw.guardedReply(q, fwErr(http.StatusBadRequest, msg)) }
	if !q.isObj {
		return bad400("invalid request body: one JSON object expected"), nil
	}
	for _, k := range []string{"enabled", "incarnation"} {
		if v, ok := q.body[k]; !ok || string(bytes.TrimSpace(v)) == "null" {
			return bad400(k + " is required"), nil
		}
	}
	var body struct {
		Enabled     bool  `json:"enabled"`
		Incarnation int64 `json:"incarnation"`
	}
	if err := fwDecodeStrict(q.raw, &body); err != nil {
		return bad400(`invalid request body: expected {"enabled": <bool>, "incarnation": <integer>}`), nil
	}
	if body.Incarnation <= 0 {
		return bad400("incarnation is required and must be a positive integer"), nil
	}
	ia, bad := fw.guardIncarnation(q, body.Incarnation)
	if bad != nil {
		return bad, nil
	}
	return nil, func() *fwResp {
		if _, moved := fw.tenantAtLocked(q.key.tenant, ia); moved != nil {
			return fw.guardedReply(q, moved)
		}
		s := fw.scheduleLocked(q, plugin)
		if s == nil {
			if plugin {
				// plugins/scheduler/routes.go: {"error": "schedule not found"}, no `detail`; the wrapper adds `guarded`.
				return fw.guardedReply(q, fwErr(http.StatusNotFound, "schedule not found"))
			}
			return fw.guardedReply(q, fwGuardedErr(http.StatusNotFound, fmt.Sprintf("no schedule named %q", q.p1), "schedule_not_found"))
		}
		s.enabled = body.Enabled
		return fw.guardedReply(q, fwObj(http.StatusOK, "status", map[bool]string{true: "enabled", false: "disabled"}[body.Enabled]))
	}
}
