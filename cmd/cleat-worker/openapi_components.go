package main

// The non-path parts of the OpenAPI document /api/openapi.json serves
// (cleat#4877, child B): the security schemes, the Error component, the pinned
// operationId mapping, the exclusion list, and the per-operation descriptions.
//
// Everything here is derived from the route inventory in routes.go/routes_*.go.
// Nothing in this file enumerates a route, a method or a handler a second time:
// the inventory is the router (child A) and is therefore the document's single
// source, which is what makes the drift guard in openapi_routes_test.go able to
// fail when a route is added without a document entry.

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

// The three credentials the worker accepts, as OpenAPI security schemes.
//
// tenantBearer and tenantHeader are ALTERNATIVES, not a conjunction: a tenant
// caller presents one or the other (a minted API key as a bearer token, or the
// same key in X-Cleat-API-Key), and the auth chain accepts either. That is why
// tenantSecurity returns two requirement OBJECTS in one array -- in OpenAPI an
// object holding two scheme names means the caller must present both, and an
// array of objects means any one of them suffices.
func securitySchemes() map[string]any {
	return map[string]any{
		"tenantBearer": map[string]any{
			"type":   "http",
			"scheme": "bearer",
			"description": "A tenant API key presented as a bearer token. The same key is accepted in the " +
				"X-Cleat-API-Key header (tenantHeader); either one identifies the calling tenant.",
		},
		"tenantHeader": map[string]any{
			"type": "apiKey",
			"in":   "header",
			"name": "X-Cleat-API-Key",
			"description": "A tenant API key in the X-Cleat-API-Key header. Alternative to tenantBearer, " +
				"not an addition to it.",
		},
		"operatorBearer": map[string]any{
			"type":   "http",
			"scheme": "bearer",
			// Every operation carrying authOperator or authTenantOrOperator is admin:
			// true under /api/admin/*, and every one of those routes carries
			// gateAdminAPIOnly -- so a bearer token that is an OPERATOR credential
			// is only meaningful behind the admin gate. That predicate is asserted
			// by TestOperatorCredentialedOperationsAreAdminOperations, not counted here.
			"description": "An operator credential as a bearer token. Valid only on /api/admin/* operations, " +
				"and only while the worker runs with --enable-admin-api.",
		},
	}
}

// tenantSecurity is the top-level security requirement: a tenant caller may
// present either tenant credential. Operations that inherit it (everything with
// authTenant) emit no security key of their own.
func tenantSecurity() []any {
	return []any{
		map[string]any{"tenantBearer": []any{}},
		map[string]any{"tenantHeader": []any{}},
	}
}

// adminSecurity is the requirement for an operation carrying authOperator or
// authTenantOrOperator: an operator bearer token, or either tenant credential. The tenant arms are not
// decoration -- while --enable-admin-api is on, an ordinary tenant key reaches
// /api/admin/* (see apiServer.adminAPIOnly's comment in app.go: the gate answers
// "is this deployment's admin surface on", not "who is this caller"). The handler
// then decides: POST drain, POST retention/sweep and GET capabilities refuse a
// tenant key with a declared 403, and GET health answers it with the reduced body
// (cleat#5297). The document carries that in those responses, not in this value.
func adminSecurity() []any {
	return []any{
		map[string]any{"operatorBearer": []any{}},
		map[string]any{"tenantBearer": []any{}},
		map[string]any{"tenantHeader": []any{}},
	}
}

// securityFor maps an operation's declared credential onto its OpenAPI
// `security` value. The bool reports whether the key must be emitted at all.
//
//   - authPublic -> the EMPTY ARRAY, emitted. It must be emitted rather than
//     omitted: OpenAPI inherits the top-level requirement when the key is
//     absent, so only an explicit [] marks an operation anonymous.
//   - authTenant -> not emitted, so the operation inherits tenantSecurity().
//   - authOperator and authTenantOrOperator -> the same three alternative
//     objects. They are deliberately identical: both mean "an operator
//     credential or a tenant credential", and OpenAPI has no way to say which
//     of the two a caller's credential is meant to be. The inventory therefore
//     carries the distinction the document cannot: authOperator marks an
//     operation a tenant key is refused on, authTenantOrOperator one a tenant key
//     (or, for the id-only instance actions, a header-resolved operator) reaches,
//     and TestTheAdminOperationsCarryTheirAuthClass pins which is which. The
//     default arm panics rather than silently emitting nothing.
func securityFor(kind authKind) (any, bool) {
	switch kind {
	case authPublic:
		return []any{}, true
	case authTenant:
		return nil, false
	case authOperator, authTenantOrOperator:
		return adminSecurity(), true
	default:
		panic("openapi: no security mapping for authKind " + string(kind))
	}
}

// errorSchema is the shape every refusal on this API actually has. Measured
// against the writers: apiServer.writeError emits {error} plus optionally
// detail and status (server.go), writeChangeFeedError emits {error, detail}
// (changes_route.go), and the admin refusals emit {error, reason}. There is no
// `code` field anywhere in the tree, so none is documented.
func errorSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"error":  map[string]any{"type": "string", "description": "The refusal, in prose."},
			"detail": map[string]any{"type": "string", "description": "A machine-readable detail value, where the writer supplies one."},
			"reason": map[string]any{"type": "string", "description": "A short reason string, where the writer supplies one instead of a detail."},
			"status": map[string]any{"type": "integer", "description": "The status code repeated in the body, where the writer supplies one."},
		},
		"required": []string{"error"},
	}
}

// errorResponse is the shared refusal response every operation's `default`
// references. `default` rather than a list of statuses: specific failure codes
// are the handler's business, and a document that hand-copied them here would be
// a second place they could drift from the code (cleat#4877 child C owns them).
func errorResponse() map[string]any {
	return map[string]any{
		"description": "The request was refused. The body is the shared Error shape.",
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": map[string]any{"$ref": "#/components/schemas/Error"},
			},
		},
	}
}

// operationIDBase is the pinned operationId mapping for a non-start operation,
// before collisions are resolved (see operationIDs):
//
//	lowercase method + template, with the template's leading "/" supplying the
//	only separator between them, then "{x}" -> "by_<x>", then the remaining "/"
//	-> "_", then sanitiseOperationID.
//
// The signal operation is therefore post_api_workflows_by_id_signal. That exact
// string is pinned by a test here, because cleat#4877's child D indexes the
// generated document by it.
//
// sanitiseOperationID maps EVERY rune outside [A-Za-z0-9_] to "_" and does NOT
// uniquify. It is not the identity on today's templates: a hyphen or a dot is
// rewritten (GET /api/openapi.json is get_api_openapi_json, and
// /api/versions/by-name/{name} carries "by_name"). That makes two collision
// sources, and operationIDs groups on the post-sanitise base, so both are
// disambiguated: the by_<x> rewrite (GET /api/x/{a} and GET /api/x/by_a both
// become get_api_x_by_a) and the character rewrite (GET /api/a-b and
// GET /api/a_b both become get_api_a_b). Distinct ids on the current inventory
// are a fact about the current inventory, not a property of the mapping, so
// operationIDs resolves collisions the same way stemsFor resolves
// workflow-name collisions.
func operationIDBase(op *apiOperation) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(op.method))
	rest := op.template
	for {
		i := strings.IndexByte(rest, '{')
		if i < 0 {
			b.WriteString(rest)
			break
		}
		j := strings.IndexByte(rest[i:], '}')
		if j < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:i])
		b.WriteString("by_")
		b.WriteString(rest[i+1 : i+j])
		rest = rest[i+j+1:]
	}
	return sanitiseOperationID(strings.ReplaceAll(b.String(), "/", "_"))
}

// operationIDs is a TOTAL mapping from each operation to its operationId.
//
// A collision is resolved by disambiguating EVERY member of the colliding group
// with a sha256 prefix, exactly as stemsFor does for workflow names -- not just
// the later members, because then the result would depend on the order the
// operations were declared in. The hash input is the (method, template) pair,
// which is unique by construction (it is the identity the drift guard compares
// on).
func operationIDs(ops []*apiOperation) map[*apiOperation]string {
	group := make(map[string][]*apiOperation, len(ops))
	for _, op := range ops {
		base := operationIDBase(op)
		group[base] = append(group[base], op)
	}

	ids := make(map[*apiOperation]string, len(ops))
	for _, op := range ops {
		base := operationIDBase(op)
		if len(group[base]) == 1 {
			ids[op] = base
			continue
		}
		sum := sha256.Sum256([]byte(op.method + " " + op.template))
		ids[op] = base + "_" + hex.EncodeToString(sum[:4])
	}
	return ids
}

// staticOps is every documented operation the document renders as a templated
// path: the inventory's operations minus the dynamic family, whose document
// form is the per-definition literal start paths. This is the one place that
// decides what "static" means, so the renderer and the drift guard cannot
// disagree about it.
//
// BOUND IN init(), NOT BY A PACKAGE-LEVEL INITIALIZER EXPRESSION, and that is
// load-bearing rather than style. The inventory's own initializers reach this
// list: apiRouteInventory -> openAPIDocumentRoute's serve closure ->
// handleOpenAPIDocument -> buildOpenAPIDocument -> here. An initializer
// expression that read the inventory would therefore close an initialization
// cycle the compiler rejects, which is the same constraint routes.go's
// dispatcher bindings are written around. init() sits outside the
// initialization-dependency graph, so the edge is made there.
var staticOps []*apiOperation

func init() {
	staticOps = staticOperations()
	inventoryExclusionRows = inventoryExclusions()
}

// documentSchemas merges the registered components into the document's schemas.
//
// The result-schema map is per-request (its keys come from the caller tenant's
// workflow names); the component registry is process-wide. Merging them is where
// the two namespaces meet, so a collision is a PANIC naming the key rather than
// a silent overwrite: an overwritten schema is invisible in the response and is
// exactly what TestTwoWorkflowsWhoseNamesSanitiseAlikeDoNotCollide exists to
// catch one namespace over. Because result-schema keys are tenant-derived, the
// panic is reachable from a live GET /api/openapi.json, and its message is the
// only diagnosis the handler log will carry.
//
// Called at document-build time, never in init(): see componentSchemas.
func documentSchemas(resultSchemas map[string]any) map[string]any {
	out := make(map[string]any, len(resultSchemas)+len(componentRegistry))
	for name, schema := range resultSchemas {
		out[name] = schema
	}
	for name, schema := range componentSchemas() {
		if _, exists := out[name]; exists {
			panic("openapi: component schema " + name + " collides with an existing schema under the same key")
		}
		out[name] = schema
	}
	return out
}

// inventoryExclusionRows is the x-cleat-excluded rows the inventory itself
// supplies (one per entry with no operations). Bound in init() for the same
// reason staticOps is: xCleatExcluded is reached from the OpenAPI handler, which
// the inventory's own initializers reach, so reading the inventory inside it
// would close an initialization cycle.
var inventoryExclusionRows []any

// inventoryExclusions lists the inventory's exclusion entries as
// x-cleat-excluded rows. An entry with no operations is exactly an entry that
// documents nothing, and its why is required non-empty by the inventory's own
// well-formedness guard, so the row cannot be blank.
func inventoryExclusions() []any {
	rows := make([]any, 0, 2)
	for _, rt := range apiRouteInventory {
		if len(rt.ops) != 0 {
			continue
		}
		rows = append(rows, map[string]any{"pattern": rt.pattern, "why": rt.why})
	}
	return rows
}

// staticOperations collects the static operation set. It reads the inventory
// directly; only its RESULT is bound in init (see staticOps).
func staticOperations() []*apiOperation {
	var ops []*apiOperation
	for _, rt := range apiRouteInventory {
		for _, op := range rt.ops {
			if op.dynamicFamily {
				continue
			}
			ops = append(ops, op)
		}
	}
	return ops
}

// pathParamNames returns the {x} placeholders of an OpenAPI path template, in
// order of appearance.
func pathParamNames(template string) []string {
	var names []string
	for i := 0; i < len(template); i++ {
		if template[i] != '{' {
			continue
		}
		j := strings.IndexByte(template[i:], '}')
		if j < 0 {
			break
		}
		names = append(names, template[i+1:i+j])
		i += j
	}
	return names
}

// pathParameters derives a path item's parameter list from its template.
//
// Total and unable to drift: OpenAPI requires every placeholder in a path to be
// declared, and the placeholder set is visible in the template itself, so there
// is no list here to keep in step by hand.
//
// DECIDED (cleat#4877 child C1), so the item has an owner rather than a comment
// naming one that never picked it up: every placeholder is typed "string", and
// no later child types them. Two handlers parse their placeholder as an integer
// ({step} in the admin resolve-step operation and {version} in the engine's
// version routes), which this documents as a string. OpenAPI path parameters are
// strings on the wire, and a per-template integer typing would be a
// hand-maintained special case -- exactly the drift this task exists to stop.
func pathParameters(template string) []any {
	names := pathParamNames(template)
	if len(names) == 0 {
		return nil
	}
	params := make([]any, 0, len(names))
	for _, name := range names {
		params = append(params, map[string]any{
			"name":     name,
			"in":       "path",
			"required": true,
			"schema":   map[string]any{"type": "string"},
		})
	}
	return params
}

// operationDescriptions carries the descriptions that are about a specific
// operation rather than a family. Keyed by (method, template), and a row whose
// operation is renamed or removed would otherwise go inert -- silently describing
// nothing. TestTheDocumentCarriesThePinnedDetails checks every key here against
// the inventory, so a stale row fails rather than evaporates.
//
// GET /api/workflows/changes answers 410 with
// detail "change_feed_cursor_expired" when the caller's cursor is no longer
// valid (change_feed_wait.go's writeChangeFeedReadError), which is the one
// refusal on this API a client must handle differently from the rest -- the
// recovery is a resync, not a retry.
var operationDescriptions = map[[2]string]string{
	{"GET", "/api/workflows/changes"}: "Read the change feed. A cursor that is no longer valid answers 410 " +
		"with the shared Error shape and detail \"change_feed_cursor_expired\"; resync with after=latest.",
	{"POST", "/api/admin/tenants/{tenant}/drop-checked"}: adminRouteDescription +
		" Send X-Confirm with the canonical tenant ID, X-Tenant-Incarnation from drop-plan, and exactly one of " +
		"X-Audit-Expect (unpadded base64url coverage, up to 16 KiB) or X-Audit-Loss: accepted. " +
		"A coverage mismatch includes observed metadata, an identity mismatch includes its phase and relation details, " +
		"and audit_unchained includes the per-stream unchained counts.",
	{"DELETE", "/api/admin/tenants/{tenant}"}: adminRouteDescription +
		" Send X-Confirm with the canonical tenant ID and X-Audit-Loss: accepted. Use drop-checked for X-Tenant-Incarnation or X-Audit-Expect.",
	{"POST", "/api/admin/tenants/{tenant}/suspend-drained"}: adminRouteDescription + drainedRouteDescription +
		" 409 `detail` is one of " + drainedGuardOrder + ", then unsettled_runs. " +
		"Suspends only if the tenant has no unsettled run, counted under its row's lock; an already suspended tenant that is drained succeeds. " +
		"A provision-scoped key reaches it for a tenant its principal created.",
	{"POST", "/api/admin/tenants/{tenant}/drop-drained"}: adminRouteDescription + drainedRouteDescription +
		" 409 `detail` is one of " + drainedGuardOrder + ", then not_suspended, unsettled_runs and the audit refusals (audit_moved, audit_unchained), in that order. " +
		"A repeat for a tenant that is already gone checks incarnation_moved first, then fence_required and fence_moved, and takes no deadline. " +
		"Send X-Confirm with the canonical tenant ID and exactly one of X-Audit-Expect or X-Audit-Loss: accepted; the incarnation is in the body, " +
		"and X-Tenant-Incarnation is refused. A repeat of a drop that committed answers 200 already_dropped only for the fence that made the tombstone. " +
		"A provision-scoped key reaches it for a tenant its principal created.",
	{"POST", "/api/admin/tenants/{tenant}/resume-drained"}: adminRouteDescription + drainedRouteDescription +
		" The only 409 `detail` is incarnation_moved: there is no deadline and no fence to check. " +
		"Admin scope only. Resumes only the incarnation the body names, compared on the locked row, and moves the tenant's fence.",
}

// drainedRouteDescription is what the three drained tenant routes (cleat#3552 S5c-2b) have in common. Every
// reply carries "guarded": true, and a reply without it came from a worker that has no such route. On MySQL
// the routes answer 501. The 409 `detail` values differ by route, and each route's entry names its own, in
// the order its store checks them: they are not one list, because resume-drained takes no deadline and no
// fence, suspend-drained has no suspended precondition, and a drop-drained repeat of a tenant that is gone
// checks the incarnation before the fence.
const drainedRouteDescription = " A guarded write: every reply, errors included, carries \"guarded\": true, and a reply without it came from a worker that " +
	"does not have the route. 501 on MySQL and on a sharded worker."

// drainedGuardOrder is the order checkDrained (auth/tenant_drained.go) refuses in, after the tenant row's lock is
// taken: not_after against the DATABASE clock, the fence's presence and value, then the incarnation.
const drainedGuardOrder = "request_expired, fence_required, fence_moved and incarnation_moved, checked in that order after the tenant row's lock is taken"

// adminRouteDescription is emitted on every admin operation, because the
// surprising part of /api/admin/* is not what it does but when it exists.
const adminRouteDescription = "An operator route. While this worker does not run with " +
	"--enable-admin-api it answers the same 404 an unregistered path does, so a caller cannot tell " +
	"the route exists."

// descriptionFor returns the description an operation carries, or "".
func descriptionFor(op *apiOperation) string {
	if d, ok := operationDescriptions[[2]string{op.method, op.template}]; ok {
		return d
	}
	if op.admin {
		return adminRouteDescription
	}
	return ""
}

// xCleatExcluded reconciles the document with the router: every registration an
// operator could find in the binary that this document deliberately does NOT
// describe, with the reason.
//
// Two sources. The inventory's exclusion entries are derived from it (an entry
// with no operations), so they cannot go stale. The three non-entry
// registrations are named here instead of being invented as inventory entries:
// registering them on the API mux to make them documentable would be a route
// change, and for the internal listener a security exposure.
//
// `pattern` is the registration pattern where one exists. Where the registration
// is a runtime variable there is no pattern to name, so the field carries a
// descriptive stand-in -- the `why` is what a reader needs either way.
func xCleatExcluded() []any {
	rows := make([]any, 0, len(inventoryExclusionRows)+3)
	rows = append(rows, inventoryExclusionRows...)
	return append(rows,
		map[string]any{
			"pattern": "/internal/holds/{run_id}",
			"why": "served by the worker's internal listener on its own mux behind --internal-addr; " +
				"it is not on the public API mux, and registering it there to document it would expose it",
		},
		map[string]any{
			"pattern": "<plugin-contributed routes>",
			"why": "registered by the plugin router when the binary loaded plugins; the contributed " +
				"patterns are runtime variables, so there is no static path to document",
		},
		map[string]any{
			"pattern": "<pprof routes>",
			"why": "registered on DefaultServeMux by a blank import behind --pprof-addr; this package " +
				"makes no registration for it, so it is excluded by absence",
		},
	)
}

// tagObjects is the top-level `tags` array.
//
// OpenAPI 3.1's root `tags` is an array of Tag Objects with "name" required; a
// bare []string is schema-invalid in the one artifact whose purpose is machine
// consumption. Sorted by name, because the union is built from a map and the
// document must be byte-identical across calls.
func tagObjects(ops []*apiOperation) []any {
	seen := map[string]bool{}
	for _, op := range ops {
		for _, t := range op.tags {
			seen[t] = true
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)

	tags := make([]any, 0, len(names))
	for _, name := range names {
		tags = append(tags, map[string]any{"name": name})
	}
	return tags
}

// tagsFor is the operation's own tag list, with the admin tag guaranteed on an
// admin operation. Derived from op.admin rather than from a second list, so it
// cannot disagree with the gate the route actually carries.
func tagsFor(op *apiOperation) []string {
	tags := make([]string, 0, len(op.tags)+1)
	tags = append(tags, op.tags...)
	if op.admin {
		for _, t := range tags {
			if t == "admin" {
				return tags
			}
		}
		tags = append(tags, "admin")
	}
	return tags
}
