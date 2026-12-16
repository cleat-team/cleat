package backendkit

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cleat-team/cleat/internal/auditexpect"
	"github.com/cleat-team/cleat/plugin"
)

// ErrCheckedDropUnavailable indicates that the worker lacks the checked drop route.
var ErrCheckedDropUnavailable = errors.New("backendkit: this worker does not serve drop-checked, the incarnation-bound drop route; nothing was deleted")

// ErrCheckedDropForbidden indicates that the worker forbids this checked drop request.
var ErrCheckedDropForbidden = errors.New("backendkit: checked tenant drop forbidden")

// ErrTenantNotFound indicates that the tenant is unavailable to the caller.
var ErrTenantNotFound = errors.New("backendkit: tenant not found")

// ErrUnexpectedNotFound indicates an unrecognized 404 from the checked drop route.
var ErrUnexpectedNotFound = errors.New("backendkit: unexpected not found response from drop-checked")

// ErrIncarnationMoved indicates that the planned incarnation is no longer current.
var ErrIncarnationMoved = errors.New("backendkit: tenant incarnation moved")

// AuditExpectation describes the audit coverage required for a checked tenant drop.
type AuditExpectation = auditexpect.Expectation

// AuditExpectationFromExports extracts checkpoints from verified full exports.
// Supply one reader per audit schema with both streams concatenated when both were exported.
func AuditExpectationFromExports(files map[string]io.Reader) (AuditExpectation, error) {
	return auditexpect.FromExports(files)
}

// ExpectAudit binds a drop to the plan's incarnation and the expected audit coverage.
func ExpectAudit(e AuditExpectation, plan TenantDropPlan) AuditDisposition {
	header, err := auditexpect.EncodeHeader(e)
	return AuditDisposition{
		checked:      true,
		incarnation:  planIncarnation(plan),
		expectHeader: header,
		expectErr:    err,
	}
}

// ForPlan binds accepted audit loss to the plan's incarnation on the checked drop route.
func (d AuditDisposition) ForPlan(plan TenantDropPlan) AuditDisposition {
	if d.acceptLoss {
		d.checked = true
		d.incarnation = planIncarnation(plan)
	}
	return d
}

func planIncarnation(plan TenantDropPlan) int64 {
	if plan.Incarnation == nil {
		return 0
	}
	return *plan.Incarnation
}

func (p *Provisioner) dropChecked(ctx context.Context, path string, headers http.Header) (DropTenantReply, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.c.BaseURL+path, nil)
	if err != nil {
		return DropTenantReply{}, fmt.Errorf("create checked drop request: %w", err)
	}
	req.Header = headers
	plugin.SetTraceparentFromContext(ctx, req)
	client := *p.c.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := p.c.send(&client, req)
	if err != nil {
		return DropTenantReply{}, fmt.Errorf("checked drop request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// A read error can leave a valid JSON prefix. Only a complete body
		// can establish that the worker sent no reason.
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, doRequestErrorBodyLimit))
		upstream := classifyError(resp.StatusCode, body)
		return DropTenantReply{}, classifyCheckedDrop(resp.StatusCode, body, readErr, upstream)
	}
	var reply DropTenantReply
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
		return DropTenantReply{}, fmt.Errorf("decode checked drop response: %w", err)
	}
	return reply, nil
}

type checkedDropError struct {
	kind  error
	cause error
}

func (e checkedDropError) Error() string   { return e.kind.Error() }
func (e checkedDropError) Unwrap() []error { return []error{e.kind, e.cause} }

func classifyCheckedDrop(status int, body []byte, readErr error, err error) error {
	if readErr != nil {
		body = nil
	}
	switch status {
	case http.StatusForbidden:
		return checkedDropError{ErrCheckedDropForbidden, err}
	case http.StatusNotFound:
		reason, absent := checkedDropReason(body)
		switch {
		case reason == "tenant_not_found":
			return checkedDropError{ErrTenantNotFound, err}
		case absent:
			return checkedDropError{ErrCheckedDropUnavailable, err}
		default:
			return checkedDropError{ErrUnexpectedNotFound, err}
		}
	case http.StatusConflict:
		if reason, _ := checkedDropReason(body); reason == "incarnation_moved" {
			return checkedDropError{ErrIncarnationMoved, err}
		}
	}
	return err
}

// checkedDropReason distinguishes an absent reason in a complete object from
// invalid values, case variants, and ambiguous responses.
func checkedDropReason(body []byte) (reason string, absent bool) {
	// At the read limit the bounded read cannot prove the body ended.
	if len(body) >= doRequestErrorBodyLimit || !jsontext.Value(body).IsValid() {
		return "", false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return "", false
	}
	for name := range fields {
		if name != "reason" && strings.EqualFold(name, "reason") {
			return "", false
		}
	}
	raw, present := fields["reason"]
	if !present {
		return "", true
	}
	if err := json.Unmarshal(raw, &reason); err != nil {
		return "", false
	}
	return reason, false
}
