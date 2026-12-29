package backendkit

// The /api/admin/tenants/... routes of the S5 fake worker (index in drain_fake_test.go). Each handler
// mirrors the merged server code named at it (READ, e229a0c24): a route is `arrive` (mode 501s, header and
// body checks, key lookup, early refusals) and `apply` (the compares and the write, under the store's
// lock, reading the database clock at that moment). A gate parks between the two.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	fwProvisionerUnavailable = "tenant provisioning is not available on this worker: it needs PostgreSQL or SQL Server and a worker that is not sharded"
	fwScopeGateBody          = `{"error":"this operator key's scope does not allow this route"}`
	fwConfinementBody        = `{"error":"an operator key may only be used on /api/admin/* routes"}`
)

// dispatchLocked resolves who is calling and sends the request to its route. The scope gate and the
// confinement come first (auth/operator_middleware.go), then the handler.
func (fw *fakeWorker) dispatchLocked(q *fwReq) (*fwResp, func() *fwResp) {
	if q.key == nil {
		return fwErr(http.StatusUnauthorized, "invalid or revoked API key"), nil
	}
	if strings.HasPrefix(q.path, "/api/admin/") {
		switch {
		case q.key.kind == fwKindProvision && !fwProvisionMayReach(q.route):
			return fwPlain(http.StatusForbidden, fwScopeGateBody), nil
		case fw.o.Gate403 && (q.route == "suspend-drained" || q.route == "drop-drained" || q.route == "resume-drained"):
			// The old allow-list refuses a PROVISION-scoped key only. An admin key passes the gate, finds no
			// route for the path in the tenant tail and gets the unguarded 404 (no `guarded`).
			if q.key.kind == fwKindProvision {
				return fwPlain(http.StatusForbidden, fwScopeGateBody), nil
			}
			return fwErr(http.StatusNotFound, "not found"), nil
		case fw.o.DropPlan403 && q.route == "drop-plan":
			return fwPlain(http.StatusForbidden, fwScopeGateBody), nil
		}
	} else if q.key.kind != fwKindTenant {
		return fwPlain(http.StatusForbidden, fwConfinementBody), nil
	}
	switch q.route {
	case "create-tenant":
		return fw.rCreateTenant(q)
	case "delete-tenant", "drop-checked":
		return fw.rPlainDrop(q)
	case "drop-plan":
		return fw.rDropPlan(q)
	case "suspend", "resume":
		return fw.rPlainSuspend(q)
	case "suspend-drained", "resume-drained":
		return fw.rDrainedSuspendResume(q)
	case "drop-drained":
		return fw.rDropDrained(q)
	case "recovery-key":
		return fw.rRecoveryKey(q)
	case "delete-tombstone":
		return fw.rDeleteTombstone(q)
	case "list-workflows":
		return fw.rListWorkflows(q)
	case "cancel":
		return fw.rCancel(q)
	case "cancel-guarded":
		return fw.rCancelGuarded(q)
	case "keys-list", "keys-mint":
		return fw.rKeys(q)
	case "core-schedules", "plugin-schedules":
		return fw.rScheduleListing(q)
	case "core-enable", "core-disable", "plugin-update", "plugin-delete", "plugin-trigger":
		return fw.rUnguardedSchedule(q)
	case "core-set-enabled-guarded", "plugin-set-enabled-guarded":
		return fw.rSetEnabledGuarded(q)
	}
	return fwErr(http.StatusNotFound, "not found"), nil
}

// fwProvisionMayReach is provisionMayReach's allow-list (auth/operator_scope.go) by route: resume,
// resume-drained, recovery-key and the tombstone delete are not on it.
func fwProvisionMayReach(route string) bool {
	switch route {
	case "create-tenant", "delete-tenant", "drop-plan", "suspend", "suspend-drained", "drop-checked", "drop-drained":
		return true
	}
	return false
}

func fwGuard(r *fwResp, guarded bool) *fwResp { r.guarded = guarded; return r }

// operatorActor is requireProvisionOperator: a tenant key is no operator.
func (fw *fakeWorker) operatorActor(q *fwReq, guarded bool) (creator string, admin bool, bad *fwResp) {
	if q.key.kind == fwKindTenant {
		return "", false, fwGuard(fwErr(http.StatusForbidden, "this route requires an operator credential"), guarded)
	}
	return q.key.principal, q.key.kind == fwKindAdmin, nil
}

func fwMethodRefused(q *fwReq, want string, guarded bool) *fwResp {
	if q.method == want {
		return nil
	}
	return fwGuard(fwErr(http.StatusMethodNotAllowed, "method not allowed"), guarded)
}

// fwTenantID parses the tenant segment (uuid.Parse: any case, braced, urn:uuid: and 32-digit forms) and
// returns the canonical lower-case id the store keys on. `what` is the 400 the handler gives the nil UUID;
// "" is a handler with no nil check (suspend-drained, resume-drained), where the store answers the nil
// tenant as it answers any absent one, 404 (auth/tenant_drained.go ErrTenantNotFound).
func fwTenantID(q *fwReq, guarded bool, what string) (string, *fwResp) {
	id, ok := fwParseUUID(q.p1)
	if !ok {
		return "", fwGuard(fwErr(http.StatusBadRequest, "tenant must be a UUID"), guarded)
	}
	if id == "00000000-0000-0000-0000-000000000000" && what != "" {
		return "", fwGuard(fwErr(http.StatusBadRequest, what), guarded)
	}
	return id, nil
}

func fwDecodeStrict(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("one JSON object expected")
	}
	return nil
}

// ---- drop-plan (api_admin_drop_plan.go) ----

func (fw *fakeWorker) rDropPlan(q *fwReq) (*fwResp, func() *fwResp) {
	if r := fwMethodRefused(q, http.MethodGet, false); r != nil {
		return r, nil
	}
	creator, admin, bad := fw.operatorActor(q, false)
	if bad != nil {
		return bad, nil
	}
	if fw.o.NoProvisioner {
		return fwErr(http.StatusNotImplemented, fwProvisionerUnavailable), nil
	}
	tid, bad := fwTenantID(q, false, "the default tenant cannot be dropped")
	if bad != nil {
		return bad, nil
	}
	return nil, func() *fwResp {
		t := fw.tenants[tid]
		if t == nil || (!admin && t.createdBy != creator) {
			return fwErr(http.StatusNotFound, "not found")
		}
		fw.roundLocked(t)
		var unsettled, internal int64
		for _, r := range fw.runs {
			if r.tenant == t.id && fwUnsettled(r.status) {
				unsettled++
				if r.internal {
					internal++
				}
			}
		}
		plan := map[string]any{"tenant_id": t.id, "name": t.name, "suspended": t.suspended, "unsettled_runs": unsettled,
			"tables": []any{}, "total_rows": 0, "retained": []any{}}
		if !fw.o.NoInternalCount {
			plan["unsettled_internal_runs"] = internal
		}
		if !fw.o.LegacyDropPlan {
			plan["incarnation"] = t.incarnation
			plan["now"] = fw.DB.Now().UTC().Format(time.RFC3339Nano)
			if !fw.o.PreS5d {
				plan["fence"] = t.fence
			}
		}
		return &fwResp{status: http.StatusOK, obj: plan}
	}
}

// ---- plain suspend and resume ----

func (fw *fakeWorker) rPlainSuspend(q *fwReq) (*fwResp, func() *fwResp) {
	if r := fwMethodRefused(q, http.MethodPost, false); r != nil {
		return r, nil
	}
	creator, admin, bad := fw.operatorActor(q, false)
	if bad != nil {
		return bad, nil
	}
	if fw.o.NoProvisioner {
		return fwErr(http.StatusNotImplemented, fwProvisionerUnavailable), nil
	}
	if q.route == "resume" && !admin {
		return fwErr(http.StatusForbidden, "resuming a tenant requires an admin operator key"), nil
	}
	tid, bad := fwTenantID(q, false, "the default tenant cannot be suspended")
	if bad != nil {
		return bad, nil
	}
	return nil, func() *fwResp {
		t := fw.tenants[tid]
		if t == nil || (!admin && t.createdBy != creator) {
			return fwErr(http.StatusNotFound, "not found")
		}
		t.suspended = q.route == "suspend"
		if q.route == "resume" {
			t.fence = fw.nextFenceLocked()
		}
		return fwObj(http.StatusOK, "tenant_id", t.id, "suspended", t.suspended)
	}
}

// ---- the drained routes (api_admin_suspend.go, api_admin_drop.go, auth/tenant_drained.go) ----

type fwRefusal struct {
	kind      string
	unsettled int64
	requested int64
}

var fwRefusalText = map[string]string{
	"request_expired":   "the request's not_after has passed",
	"fence_required":    "the tenant's fence is required",
	"fence_moved":       "the tenant has been resumed since its fence was read",
	"incarnation_moved": "the tenant is not the incarnation the request names",
	"not_suspended":     "the tenant must be suspended first",
	"unsettled_runs":    "the tenant has unsettled runs",
}

// fwDrainedRefusal is writeDrainedRefusal: a 409 with `detail`, `unsettled` for unsettled_runs, `guarded`.
func fwDrainedRefusal(r *fwRefusal) *fwResp {
	out := fwObj(http.StatusConflict, "error", fwRefusalText[r.kind], "detail", r.kind).G()
	if r.kind == "unsettled_runs" {
		out.obj["unsettled"] = r.unsettled
	}
	return out
}

// fwCheckedRefusal is drop-checked's and the plain drop's body: `reason`, not `detail`.
func fwCheckedRefusal(r *fwRefusal) *fwResp {
	out := fwObj(http.StatusConflict, "error", fwRefusalText[r.kind], "reason", r.kind)
	switch r.kind {
	case "unsettled_runs":
		out.obj["unsettled_runs"] = r.unsettled
	case "incarnation_moved":
		out.obj["incarnation"] = r.requested
	}
	return out
}

type fwDrainedReq struct {
	notAfter    time.Time
	fence       *int64
	incarnation int64
}

// checkDrainedLocked is auth.checkDrained, steps 3 to 6, against the database clock read now.
func (fw *fakeWorker) checkDrainedLocked(t *fwTenant, rq fwDrainedReq) *fwRefusal {
	if !fw.DB.Now().Before(rq.notAfter) {
		return &fwRefusal{kind: "request_expired"}
	}
	if !fw.o.PreS5d {
		if rq.fence == nil {
			return &fwRefusal{kind: "fence_required"}
		}
		if !fw.o.FenceCompareOff && *rq.fence != t.fence {
			return &fwRefusal{kind: "fence_moved"}
		}
	}
	if rq.incarnation != t.incarnation {
		return &fwRefusal{kind: "incarnation_moved", requested: rq.incarnation}
	}
	return nil
}

func (fw *fakeWorker) unsettledCountLocked(tid string) int64 {
	var n int64
	for _, r := range fw.runs {
		if r.tenant == tid && fwUnsettled(r.status) {
			n++
		}
	}
	return n
}

// fwParseDrainedBody is parseDrainedBody: strict, `fence` an unknown field before S5d, incarnation then
// not_after checked in the handler's order.
func (fw *fakeWorker) fwParseDrainedBody(q *fwReq) (fwDrainedReq, *fwResp) {
	var body struct {
		NotAfter    string `json:"not_after"`
		Fence       *int64 `json:"fence"`
		Incarnation int64  `json:"incarnation"`
	}
	var err error
	if fw.o.PreS5d {
		var old struct {
			NotAfter    string `json:"not_after"`
			Incarnation int64  `json:"incarnation"`
		}
		err = fwDecodeStrict(q.raw, &old)
		body.NotAfter, body.Incarnation = old.NotAfter, old.Incarnation
	} else {
		err = fwDecodeStrict(q.raw, &body)
	}
	if err != nil {
		return fwDrainedReq{}, fwErr(http.StatusBadRequest, "invalid request body").G()
	}
	if body.Incarnation <= 0 {
		return fwDrainedReq{}, fwErr(http.StatusBadRequest, "incarnation is required and must be a positive integer").G()
	}
	na, err := time.Parse(time.RFC3339Nano, body.NotAfter)
	if err != nil {
		return fwDrainedReq{}, fwErr(http.StatusBadRequest, "not_after is required and must be an RFC 3339 time").G()
	}
	return fwDrainedReq{notAfter: na, fence: body.Fence, incarnation: body.Incarnation}, nil
}

func fwDrainedReply(t *fwTenant, suspended bool) *fwResp {
	return fwObj(http.StatusOK, "tenant_id", t.id, "suspended", suspended, "fence", t.fence, "incarnation", t.incarnation).G()
}

func (fw *fakeWorker) rDrainedSuspendResume(q *fwReq) (*fwResp, func() *fwResp) {
	if r := fwMethodRefused(q, http.MethodPost, true); r != nil {
		return r, nil
	}
	creator, admin, bad := fw.operatorActor(q, true)
	if bad != nil {
		return bad, nil
	}
	if fw.o.NoProvisioner {
		return fwErr(http.StatusNotImplemented, fwProvisionerUnavailable).G(), nil
	}
	if q.route == "resume-drained" {
		if fw.o.OlderResume {
			if !fw.o.OlderResumeExecutesPlain {
				return fwErr(http.StatusNotFound, "not found"), nil
			}
			// The known-positive switch: the older worker's reply is a plain resume by id, counted
			// unguarded under the REQUESTING key's origin.
			return nil, func() *fwResp {
				fw.unguarded[q.key.origin]++
				if t := fw.tenants[q.p1]; t != nil {
					t.suspended, t.fence = false, fw.nextFenceLocked()
				}
				return fwObj(http.StatusOK, "tenant_id", q.p1, "suspended", false)
			}
		}
		if !admin {
			return fwErr(http.StatusForbidden, "resuming a tenant requires an admin operator key").G(), nil
		}
	}
	tid, bad := fwTenantID(q, true, "")
	if bad != nil {
		return bad, nil
	}
	if q.route == "resume-drained" {
		var body struct {
			Incarnation int64 `json:"incarnation"`
		}
		if err := fwDecodeStrict(q.raw, &body); err != nil {
			return fwErr(http.StatusBadRequest, "invalid request body").G(), nil
		}
		if body.Incarnation <= 0 {
			return fwErr(http.StatusBadRequest, "incarnation is required and must be a positive integer").G(), nil
		}
		return nil, func() *fwResp {
			t := fw.tenants[tid]
			if t == nil {
				return fwErr(http.StatusNotFound, "not found").G()
			}
			if t.incarnation != body.Incarnation {
				return fwDrainedRefusal(&fwRefusal{kind: "incarnation_moved", requested: body.Incarnation})
			}
			t.suspended, t.fence = false, fw.nextFenceLocked()
			return fwDrainedReply(t, false)
		}
	}
	rq, bad := fw.fwParseDrainedBody(q)
	if bad != nil {
		return bad, nil
	}
	return nil, func() *fwResp {
		t := fw.tenants[tid]
		if t == nil || (!admin && t.createdBy != creator) {
			return fwErr(http.StatusNotFound, "not found").G()
		}
		if ref := fw.checkDrainedLocked(t, rq); ref != nil {
			return fwDrainedRefusal(ref)
		}
		if n := fw.unsettledCountLocked(t.id); n > 0 {
			return fwDrainedRefusal(&fwRefusal{kind: "unsettled_runs", unsettled: n})
		}
		t.suspended = true
		return fwDrainedReply(t, true)
	}
}

// fwValidAuditExpect is the shape of a well-formed X-Audit-Expect: unpadded base64url of a JSON object.
// The fake does not compare it with anything (index: NOT MODELLED).
func fwValidAuditExpect(h string) bool {
	if len(h) > 1<<15 || strings.ContainsAny(h, "\r\n") {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(h)
	if err != nil {
		return false
	}
	var m map[string]json.RawMessage
	return json.Unmarshal(b, &m) == nil && m != nil
}

// fwReadAuditDisposition is readAuditDisposition (api_admin_drop.go): exactly one of X-Audit-Expect and
// X-Audit-Loss: accepted. expect reports whether an expectation was sent.
func fwReadAuditDisposition(q *fwReq, guarded bool) (expect bool, bad *fwResp) {
	e, l := q.hdr.Values("X-Audit-Expect"), q.hdr.Values("X-Audit-Loss")
	switch {
	case len(e) > 1 || len(l) > 1 || len(e) != 0 && len(l) != 0:
		return false, fwGuard(fwErr(http.StatusBadRequest, "send exactly one audit disposition header"), guarded)
	case len(e) == 1:
		if !fwValidAuditExpect(e[0]) {
			return false, fwGuard(fwErr(http.StatusBadRequest, "invalid X-Audit-Expect header"), guarded)
		}
		return true, nil
	case len(l) == 1 && l[0] == "accepted":
		return false, nil
	}
	return false, fwGuard(fwObj(http.StatusBadRequest, "error", "an audit disposition is required", "reason", "audit_disposition_required"), guarded)
}

func fwAuditHeads(t *fwTenant) (map[string]any, map[string]any) {
	return map[string]any{"seq": 10 + t.incarnation, "hash": "access-" + t.id + "-" + strconv.FormatInt(t.incarnation, 10)},
		map[string]any{"seq": 20 + t.incarnation, "hash": "domain-" + t.id + "-" + strconv.FormatInt(t.incarnation, 10)}
}

// commitDropLocked writes the tombstone and removes the tenant with its runs and schedules (a key of that
// incarnation stops resolving because the tenant row is gone or another incarnation).
func (fw *fakeWorker) commitDropLocked(t *fwTenant, droppedBy string, fence *int64) *fwTombstone {
	tb := &fwTombstone{id: t.id, name: t.name, incarnation: t.incarnation, fence: fence, createdBy: t.createdBy,
		droppedBy: droppedBy, droppedAt: fw.DB.Now()}
	fw.tombs[t.id] = tb
	fw.former[t.id] = t
	delete(fw.tenants, t.id)
	for id, r := range fw.runs {
		if r.tenant == t.id {
			delete(fw.runs, id)
		}
	}
	kept := fw.scheds[:0]
	for _, s := range fw.scheds {
		if s.tenant != t.id {
			kept = append(kept, s)
		}
	}
	fw.scheds = kept
	return tb
}

// dropReply is DropTenantReplyWire. A repeat (already_dropped) carries no audit_expectation.
func (fw *fakeWorker) dropReplyLocked(tb *fwTombstone, already bool, expectation string) *fwResp {
	ghost := &fwTenant{id: tb.id, incarnation: tb.incarnation}
	a, d := fwAuditHeads(ghost)
	out := fwObj(http.StatusOK, "tenant_id", tb.id, "dropped", true, "already_dropped", already,
		"dropped_at", tb.droppedAt.UTC().Format("2006-01-02T15:04:05.000000Z07:00"), "dropped_by", tb.droppedBy,
		"incarnation", tb.incarnation, "audit_chain", a, "audit_domain_chain", d)
	if expectation != "" && !already {
		out.obj["audit_expectation"] = expectation
	}
	return out
}

func (fw *fakeWorker) rDropDrained(q *fwReq) (*fwResp, func() *fwResp) {
	if r := fwMethodRefused(q, http.MethodPost, true); r != nil {
		return r, nil
	}
	creator, admin, bad := fw.operatorActor(q, true)
	if bad != nil {
		return bad, nil
	}
	if fw.o.NoProvisioner {
		return fwErr(http.StatusNotImplemented, fwProvisionerUnavailable).G(), nil
	}
	tid, bad := fwTenantID(q, true, "the default tenant cannot be dropped")
	if bad != nil {
		return bad, nil
	}
	if c := q.hdr.Values("X-Confirm"); len(c) != 1 || c[0] != tid {
		return fwErr(http.StatusBadRequest, "X-Confirm header must be the id of the tenant being dropped").G(), nil
	}
	if len(q.hdr.Values("X-Tenant-Incarnation")) != 0 {
		return fwErr(http.StatusBadRequest, "X-Tenant-Incarnation is not accepted here: send the incarnation in the body").G(), nil
	}
	expect, bad := fwReadAuditDisposition(q, true)
	if bad != nil {
		return bad, nil
	}
	rq, bad := fw.fwParseDrainedBody(q)
	if bad != nil {
		return bad, nil
	}
	notFound := func() *fwResp {
		return fwObj(http.StatusNotFound, "error", "not found", "reason", "tenant_not_found").G()
	}
	return nil, func() *fwResp {
		t := fw.tenants[tid]
		if t == nil {
			tb := fw.tombs[tid]
			if tb == nil || (!admin && tb.createdBy != creator) {
				return notFound()
			}
			if rq.incarnation != tb.incarnation {
				return fwDrainedRefusal(&fwRefusal{kind: "incarnation_moved", requested: rq.incarnation})
			}
			if !fw.o.PreS5d {
				if rq.fence == nil {
					return fwDrainedRefusal(&fwRefusal{kind: "fence_required"})
				}
				if tb.fence == nil || *tb.fence != *rq.fence {
					return fwDrainedRefusal(&fwRefusal{kind: "fence_moved"})
				}
			}
			return fw.dropReplyLocked(tb, true, "").G()
		}
		if !admin && t.createdBy != creator {
			return notFound()
		}
		if ref := fw.checkDrainedLocked(t, rq); ref != nil {
			return fwDrainedRefusal(ref)
		}
		if !t.suspended {
			return fwDrainedRefusal(&fwRefusal{kind: "not_suspended"})
		}
		if n := fw.unsettledCountLocked(t.id); n > 0 {
			return fwDrainedRefusal(&fwRefusal{kind: "unsettled_runs", unsettled: n})
		}
		var fence *int64
		if !fw.o.PreS5d {
			f := t.fence
			fence = &f
		}
		exp := "none"
		if expect {
			exp = "matched"
		}
		return fw.dropReplyLocked(fw.commitDropLocked(t, creator, fence), false, exp).G()
	}
}

// rPlainDrop serves the plain DELETE and drop-checked (api_admin_drop.go readDropHeaders): both unguarded.
func (fw *fakeWorker) rPlainDrop(q *fwReq) (*fwResp, func() *fwResp) {
	checked := q.route == "drop-checked"
	if checked {
		if r := fwMethodRefused(q, http.MethodPost, false); r != nil {
			return r, nil
		}
	}
	creator, admin, bad := fw.operatorActor(q, false)
	if bad != nil {
		return bad, nil
	}
	if fw.o.NoProvisioner {
		return fwErr(http.StatusNotImplemented, fwProvisionerUnavailable), nil
	}
	tid, bad := fwTenantID(q, false, "the default tenant cannot be dropped")
	if bad != nil {
		return bad, nil
	}
	if c := q.hdr.Values("X-Confirm"); len(c) != 1 || c[0] != tid {
		return fwErr(http.StatusBadRequest, "X-Confirm header must be the id of the tenant being dropped"), nil
	}
	var wantInc *int64
	inc := q.hdr.Values("X-Tenant-Incarnation")
	if checked {
		if len(inc) == 0 {
			return fwObj(http.StatusBadRequest, "error", "X-Tenant-Incarnation is required", "reason", "incarnation_required"), nil
		}
		n, err := strconv.ParseInt(inc[0], 10, 64)
		if len(inc) != 1 || err != nil || n <= 0 || strings.Trim(inc[0], "0123456789") != "" {
			return fwErr(http.StatusBadRequest, "X-Tenant-Incarnation must be a positive decimal integer"), nil
		}
		wantInc = &n
	} else if len(inc) != 0 || len(q.hdr.Values("X-Audit-Expect")) != 0 {
		return fwErr(http.StatusBadRequest, "X-Tenant-Incarnation and X-Audit-Expect require drop-checked"), nil
	}
	expect, bad := fwReadAuditDisposition(q, false)
	if bad != nil {
		return bad, nil
	}
	return nil, func() *fwResp {
		t := fw.tenants[tid]
		notFound := func() *fwResp {
			if checked {
				return fwObj(http.StatusNotFound, "error", "not found", "reason", "tenant_not_found")
			}
			return fwErr(http.StatusNotFound, "not found")
		}
		if t == nil {
			tb := fw.tombs[tid]
			if tb == nil || (!admin && tb.createdBy != creator) {
				return notFound()
			}
			if wantInc != nil && *wantInc != tb.incarnation {
				return fwCheckedRefusal(&fwRefusal{kind: "incarnation_moved", requested: *wantInc})
			}
			return fw.dropReplyLocked(tb, true, "")
		}
		if !admin && t.createdBy != creator {
			return notFound()
		}
		if wantInc != nil && *wantInc != t.incarnation {
			return fwCheckedRefusal(&fwRefusal{kind: "incarnation_moved", requested: *wantInc})
		}
		if !t.suspended {
			return fwCheckedRefusal(&fwRefusal{kind: "not_suspended"})
		}
		if n := fw.unsettledCountLocked(t.id); n > 0 {
			return fwCheckedRefusal(&fwRefusal{kind: "unsettled_runs", unsettled: n})
		}
		exp := "none"
		if expect {
			exp = "matched"
		}
		return fw.dropReplyLocked(fw.commitDropLocked(t, creator, nil), false, exp)
	}
}

// ---- recovery-key (api_admin_recovery_key.go, auth/tenant_recovery_key.go) ----

func (fw *fakeWorker) rRecoveryKey(q *fwReq) (*fwResp, func() *fwResp) {
	if r := fwMethodRefused(q, http.MethodPost, false); r != nil {
		return r, nil
	}
	_, admin, bad := fw.operatorActor(q, false)
	if bad != nil {
		return bad, nil
	}
	// provisionActor is the operator check THEN the provisioner check, and both come before the admin check.
	if fw.o.NoProvisioner {
		return fwErr(http.StatusNotImplemented, fwProvisionerUnavailable), nil
	}
	if !admin {
		return fwErr(http.StatusForbidden, "minting a recovery key requires an admin-scoped operator key"), nil
	}
	tid, bad := fwTenantID(q, false, "the default tenant has no recovery key")
	if bad != nil {
		return bad, nil
	}
	if q.hdr.Get("X-Confirm") != tid {
		return fwErr(http.StatusBadRequest, "X-Confirm header must be the id of the tenant being recovered"), nil
	}
	var body struct {
		Reason      string `json:"reason"`
		Incarnation *int64 `json:"incarnation"`
	}
	if err := fwDecodeStrict(q.raw, &body); err != nil {
		return fwErr(http.StatusBadRequest, "invalid request body: expected {\"reason\": \"...\"} and optionally an incarnation"), nil
	}
	if msg := fwRecoveryReasonRefusal(body.Reason); msg != "" {
		return fwErr(http.StatusBadRequest, msg), nil
	}
	if body.Incarnation != nil && *body.Incarnation <= 0 {
		return fwErr(http.StatusBadRequest, "incarnation must be a positive integer"), nil
	}
	return nil, func() *fwResp {
		t := fw.tenants[tid]
		if t == nil {
			return fwErr(http.StatusNotFound, "not found")
		}
		if body.Incarnation != nil && *body.Incarnation != t.incarnation {
			// `detail`, not `reason`, and no `guarded` (api_admin_recovery_key.go).
			return fwObj(http.StatusConflict, "error", "the tenant is not the incarnation the request names", "detail", "incarnation_moved")
		}
		if t.suspended {
			return fwObj(http.StatusConflict, "error", "the tenant is suspended", "reason", "tenant_suspended")
		}
		var live []string
		for _, k := range fw.keys {
			if k.kind == fwKindTenant && k.tenant == t.id && k.incarnation == t.incarnation && !k.revoked {
				live = append(live, k.id)
			}
		}
		if len(live) > 0 {
			return fwObj(http.StatusConflict, "error", "the tenant has a live key", "reason", "tenant_has_live_keys", "live_keys", live)
		}
		k := fw.newKeyLocked(fwKindTenant, "", t.id, t.incarnation, fwOriginHelper)
		// 201 and no-store, as RecoveryKeyReplyWire is written (api_admin_recovery_key.go).
		return fwObj(http.StatusCreated, "tenant_id", t.id, "key_id", k.id, "secret", k.secret, "provisional", true,
			"expires_at", fw.Clock.Now().Add(15*time.Minute).UTC().Format(time.RFC3339), "valid_for_seconds", 900,
			"next", "Use this key to POST /api/keys for a permanent key, then DELETE /api/keys/"+k.id+" to revoke the recovery one.").
			H("Cache-Control", "no-store")
	}
}

func (fw *fakeWorker) rDeleteTombstone(q *fwReq) (*fwResp, func() *fwResp) {
	_, admin, bad := fw.operatorActor(q, false)
	if bad != nil {
		return bad, nil
	}
	if fw.o.NoProvisioner {
		return fwErr(http.StatusNotImplemented, fwProvisionerUnavailable), nil
	}
	if !admin {
		return fwErr(http.StatusForbidden, "deleting a tombstone requires an admin-scoped operator key"), nil
	}
	tid, bad := fwTenantID(q, false, "the default tenant has no tombstone")
	if bad != nil {
		return bad, nil
	}
	if q.hdr.Get("X-Confirm") != tid {
		return fwErr(http.StatusBadRequest, "X-Confirm header must be the id of the tenant whose tombstone is being deleted"), nil
	}
	return nil, func() *fwResp {
		tb := fw.tombs[tid]
		if tb == nil {
			return fwErr(http.StatusNotFound, "there is no tombstone for that tenant id")
		}
		delete(fw.tombs, tid)
		return fwObj(http.StatusOK, "tenant_id", tid, "tombstone_deleted", true, "tombstone",
			map[string]any{"tenant_id": tid, "name": tb.name, "created_by": tb.createdBy, "dropped_by": tb.droppedBy})
	}
}

// ---- create (api_admin_provision.go) ----

func (fw *fakeWorker) rCreateTenant(q *fwReq) (*fwResp, func() *fwResp) {
	creator, _, bad := fw.operatorActor(q, false)
	if bad != nil {
		return bad, nil
	}
	if fw.o.NoProvisioner {
		return fwErr(http.StatusNotImplemented, fwProvisionerUnavailable), nil
	}
	var body struct {
		TenantID    string `json:"tenant_id"`
		Name        string `json:"name"`
		DisplayName string `json:"display_name"`
		OrgID       string `json:"org_id"`
		OrgName     string `json:"org_name"`
		Key         struct {
			Description string `json:"description"`
		} `json:"key"`
	}
	if err := fwDecodeStrict(q.raw, &body); err != nil {
		return fwErr(http.StatusBadRequest, "invalid request body: "+err.Error()), nil
	}
	if body.TenantID != "" && !fwIsUUID(body.TenantID) {
		return fwErr(http.StatusBadRequest, "tenant_id must be a UUID"), nil
	}
	if (body.OrgID == "") == (strings.TrimSpace(body.OrgName) == "") {
		return fwErr(http.StatusBadRequest, "give exactly one of org_id and org_name"), nil
	}
	return nil, func() *fwResp {
		id := body.TenantID
		if id == "" {
			fw.tenantSeq++
			id = fwUUID("00000000-0000-4000-8000", fw.tenantSeq)
		}
		if fw.tombs[id] != nil {
			// writeProvisionError: {"error", "reason"}.
			return fwObj(http.StatusConflict, "error", "the tenant id was dropped; delete its tombstone to use it again", "reason", "tenant_id_dropped")
		}
		name := body.Name
		if name == "" {
			name = "tenant-" + id
		}
		outcome := "created"
		t := fw.tenants[id]
		var key *fwKey
		switch {
		case t == nil:
			t = fw.createTenantLocked(id, name, creator)
			key = fw.newKeyLocked(fwKindTenant, "", id, t.incarnation, fwOriginHelper)
		case t.createdBy != creator:
			return fwObj(http.StatusConflict, "error", "the tenant exists", "reason", "tenant_exists")
		default:
			outcome = "exists"
		}
		// 201 when created, 200 when it already existed; the response carries a secret only when created,
		// and is never cached.
		status := http.StatusOK
		if outcome == "created" {
			status = http.StatusCreated
		}
		out := fwObj(status, "outcome", outcome, "tenant", map[string]any{"tenant_id": id, "name": t.name,
			"display_name": body.DisplayName, "org_id": body.OrgID})
		if key != nil {
			out.obj["key"] = map[string]any{"key_id": key.id, "secret": key.secret, "provisional": true, "valid_for_seconds": 900,
				"confirm": "POST /api/admin/tenants/" + id + `/confirm with {"key_id":"` + key.id + `"}`}
		}
		return out.H("Cache-Control", "no-store")
	}
}

// fwRecoveryReasonRefusal is validateRecoveryReason (api_admin_recovery_key.go): the sentence that says what
// is wrong with a reason, or "". Its length bound is 500 characters; the key-prefix test spells
// auth.OperatorKeyPrefix ("cleat_op_") out, since this file imports no cleat package.
func fwRecoveryReasonRefusal(raw string) string {
	reason := strings.TrimSpace(raw)
	switch {
	case reason == "":
		return "reason is required: say why this tenant is being recovered"
	case utf8.RuneCountInString(reason) > 500:
		return "reason is too long: at most 500 characters"
	case !utf8.ValidString(reason):
		return "reason must be valid UTF-8"
	}
	for _, r := range reason {
		if unicode.IsControl(r) {
			return "reason must not contain control characters"
		}
	}
	if lower := strings.ToLower(reason); strings.Contains(lower, "cleat_op_") || strings.Contains(lower, "cleat_sk_") {
		return "reason must not contain an API key"
	}
	if fwBareHex64.MatchString(reason) {
		return "reason must not contain a 64-digit hex string (it may be a token); refer to a digest by its first 12 digits"
	}
	return ""
}

var fwBareHex64 = regexp.MustCompile(`(?i)(?:^|[^0-9a-f])[0-9a-f]{64}(?:$|[^0-9a-f])`)
