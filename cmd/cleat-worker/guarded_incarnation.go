package main

import (
	"net/http"
	"strconv"

	"github.com/cleat-team/cleat/auth"
)

// tenantIncarnationHeader names the incarnation of the tenant the authenticating key resolved to
// (cleat#3552 S5e).
const tenantIncarnationHeader = "X-Cleat-Tenant-Incarnation"

// setTenantIncarnationHeader writes X-Cleat-Tenant-Incarnation from the request's context, and does nothing
// when the context carries no incarnation (MySQL, an engine store as the key resolver, or an operator
// credential).
//
// The value is the one the key's own resolution statement returned, put on the context by the auth
// middleware. It is NEVER a later read of admin.tenants: a request that authenticated as incarnation I1
// must keep naming I1 even when the tenant was dropped and recreated as I2 while the request was in flight,
// and a read made at reply time would name I2 and let the caller believe it wrote to the tenant it meant.
//
// GET /api/keys calls it, and the guarded schedule routes and cancel-guarded call it on every reply.
func setTenantIncarnationHeader(w http.ResponseWriter, r *http.Request) {
	if n, ok := auth.TenantIncarnationFromContext(r.Context()); ok {
		w.Header().Set(tenantIncarnationHeader, strconv.FormatInt(n, 10))
	}
}
