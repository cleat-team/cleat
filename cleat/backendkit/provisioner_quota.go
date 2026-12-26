package backendkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// ErrQuotaConflict indicates that the requested quota revision was absent or
// stale, or that a quota already existed during create.
var ErrQuotaConflict = errors.New("backendkit: quota precondition failed")

// ErrQuotaPreconditionRequired indicates that the server refused the supplied
// quota precondition.
var ErrQuotaPreconditionRequired = errors.New("backendkit: quota precondition required")

// TenantQuota is the complete configuration for a tenant's quota resource.
type TenantQuota struct {
	LimitCount    int64 `json:"limit_count"`
	WindowSeconds int32 `json:"window_seconds"`
	Enforce       bool  `json:"enforce"`
}

// GetTenantQuota reads a tenant's quota and its opaque ETag. A missing or
// inaccessible quota returns an UpstreamStatusError with status 404.
func (p *Provisioner) GetTenantQuota(ctx context.Context, tenantID, resource string) (TenantQuota, string, error) {
	return p.tenantQuota(ctx, http.MethodGet, tenantID, resource, nil, nil)
}

// SetTenantQuota creates a quota when etag is empty, or replaces the revision
// identified by etag. It returns the persisted quota and its new ETag. Errors
// for 412 and 428 match ErrQuotaConflict and ErrQuotaPreconditionRequired
// respectively and also retain the underlying UpstreamStatusError.
func (p *Provisioner) SetTenantQuota(ctx context.Context, tenantID, resource string, quota TenantQuota, etag string) (TenantQuota, string, error) {
	headers := make(http.Header)
	if etag == "" {
		headers.Set("If-None-Match", "*")
	} else {
		headers.Set("If-Match", etag)
	}
	return p.tenantQuota(ctx, http.MethodPut, tenantID, resource, headers, &quota)
}

func (p *Provisioner) tenantQuota(ctx context.Context, method, tenantID, resource string, headers http.Header, body any) (TenantQuota, string, error) {
	path := "/api/admin/tenants/" + url.PathEscape(tenantID) + "/quotas/" + url.PathEscape(resource)
	var reply TenantQuota
	h, err := p.c.doJSONWithHeaders(ctx, "tenant quota", method, path, headers, body, &reply)
	if err != nil {
		var status *UpstreamStatusError
		if errors.As(err, &status) {
			switch status.Status {
			case http.StatusPreconditionFailed:
				err = fmt.Errorf("%w: %w", ErrQuotaConflict, err)
			case http.StatusPreconditionRequired:
				err = fmt.Errorf("%w: %w", ErrQuotaPreconditionRequired, err)
			}
		}
		return TenantQuota{}, "", err
	}
	tag := h.Get("ETag")
	if tag == "" {
		return TenantQuota{}, "", errors.New("backendkit: tenant quota response is missing ETag")
	}
	return reply, tag, nil
}
