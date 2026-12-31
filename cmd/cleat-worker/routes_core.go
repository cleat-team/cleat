package main

// The core route entries: infrastructure probes, the worker-level admin routes,
// the tenant's own key and policy routes, the schedule routes, the workflow
// definition/library reads, the OpenAPI document, and the engine-installed
// version routes.
//
// Every serve closure calls a handler as an IDENTIFIER. That is deliberate and
// load-bearing twice over: the handler name is what the drift guard's
// inventory-side set (S) is computed from, so deleting an entry removes the
// reference and the guard names the now-unreachable handler; and it is why the
// guard's scan strips string literals -- handlerName/summary/why are strings and
// must not count as references.

import (
	"net/http"
	"strconv"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
)

var livezRoute = &apiRoute{
	pattern:     "/livez",
	handlerName: "handleLivez",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleLivez(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/livez", handlerName: "handleLivez",
		examplePath: "/livez", auth: authPublic, tags: []string{"infrastructure"},
		summary: "Whether this worker is live",
		responses: map[string]any{
			"2XX": jsonBodyResponse("The worker is live.", refSchema("HealthWire"), nil),
			"503": jsonBodyResponse("The worker is not live.", refSchema("HealthWire"), nil),
		},
	}},
}

var readyzRoute = &apiRoute{
	pattern:     "/readyz",
	handlerName: "handleReadyz",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleReadyz(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/readyz", handlerName: "handleReadyz",
		examplePath: "/readyz", auth: authPublic, tags: []string{"infrastructure"},
		summary: "Whether this worker is ready to take work",
		responses: map[string]any{
			"2XX": jsonBodyResponse("The worker is ready.", refSchema("HealthWire"), nil),
			"503": jsonBodyResponse("The worker is not ready.", refSchema("HealthWire"), nil),
		},
	}},
}

var healthzRoute = &apiRoute{
	pattern:     "/healthz",
	handlerName: "handleHealthz",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleHealthz(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/healthz", handlerName: "handleHealthz",
		examplePath: "/healthz", auth: authPublic, tags: []string{"infrastructure"},
		summary: "Liveness under its pre-split name",
		responses: map[string]any{
			"2XX": jsonBodyResponse("The worker is live.", refSchema("HealthWire"), nil),
			"503": jsonBodyResponse("The worker is not live.", refSchema("HealthWire"), nil),
		},
	}},
}

var metricsRoute = &apiRoute{
	pattern:     "/metrics",
	handlerName: "handleMetrics",
	serve: func(_ *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		handleMetrics(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/metrics", handlerName: "handleMetrics",
		examplePath: "/metrics", auth: authPublic, tags: []string{"infrastructure"},
		summary: "Prometheus-format metrics",
		responses: map[string]any{
			"2XX": refBodyResponse("The worker's Prometheus-format metrics.", "MetricsText", "text/plain"),
			// The 503 body is http.Error's plain text, not the MetricsText
			// payload and not the shared JSON Error: it has no registry to read.
			"503": textBodyResponse("No metrics registry is configured on this worker."),
		},
	}},
}

var adminHealthRoute = &apiRoute{
	pattern:     "/api/admin/health",
	handlerName: "handleAdminHealth",
	gate:        gateAdminAPIOnly,
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleAdminHealth(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/api/admin/health", handlerName: "handleAdminHealth",
		// Any authenticated key reaches it: an operator credential gets the full body, a
		// tenant key the five public facts (handleAdminHealth, cleat#5297).
		examplePath: "/api/admin/health", auth: authTenantOrOperator, admin: true,
		tags: []string{"admin"}, summary: "Health detail this worker does not publish publicly",
		responses: map[string]any{
			"2XX": anyOfBody("This worker's health detail: the full body for an operator credential, only the five public facts for any other key.",
				"AdminHealthWire", "AdminHealthTenantWire"),
		},
	}},
}

var adminCapabilitiesRoute = &apiRoute{
	pattern:     "/api/admin/capabilities",
	handlerName: "handleCapabilities",
	gate:        gateAdminAPIOnly,
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleCapabilities(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/api/admin/capabilities", handlerName: "handleCapabilities",
		examplePath: "/api/admin/capabilities", auth: authOperator, admin: true,
		tags: []string{"admin"}, summary: "The operator-contract view of what this process serves",
		responses: map[string]any{
			"2XX": jsonBodyResponse("The operator-contract view of what this process serves.",
				refSchema("ServedAdvertisement"), nil),
			"403": jsonBodyResponse("The caller holds no operator credential. Nothing was changed.", refSchema("Error"), nil),
		},
	}},
}

var drainRoute = &apiRoute{
	pattern:     "/api/admin/drain",
	handlerName: "handleDrain",
	gate:        gateAdminAPIOnly,
	ops: []*apiOperation{
		{
			method: http.MethodGet, template: "/api/admin/drain", handlerName: "handleDrainStatus",
			// handleDrainStatus carries no operator gate: any caller that reaches the admin
			// surface may read the status. POST drain below does gate (cleat#5297).
			examplePath: "/api/admin/drain", auth: authTenantOrOperator, admin: true,
			tags: []string{"admin"}, summary: "Read the drain status",
			serve: func(s *apiServer, c *routeCall) { s.handleDrainStatus(c.w, c.r) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The current drain status: 200. complete appears only when the worker is draining with nothing in flight.",
					refSchema("DrainStatusWire"), nil),
			},
		},
		{
			method: http.MethodPost, template: "/api/admin/drain", handlerName: "handleDrainStart",
			examplePath: "/api/admin/drain", auth: authOperator, admin: true,
			tags: []string{"admin"}, summary: "Start a graceful drain",
			serve: func(s *apiServer, c *routeCall) { s.handleDrainStart(c.w, c.r) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The drain was started: 202. complete is never set by this operation.",
					refSchema("DrainStatusWire"), nil),
				"403": jsonBodyResponse("The caller holds no operator credential. Nothing was changed.", refSchema("Error"), nil),
			},
		},
	},
}

// adminTenantsRoute provisions a tenant. Provisioning needs an OPERATOR
// credential, not merely a key; the tenant's remaining lifecycle operations are
// under /api/admin/tenants/ below.
var adminTenantsRoute = &apiRoute{
	pattern:     "/api/admin/tenants",
	handlerName: "handleProvisionTenant",
	gate:        gateAdminAPIOnly,
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleProvisionTenant(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodPost, template: "/api/admin/tenants", handlerName: "handleProvisionTenant",
		examplePath: "/api/admin/tenants", auth: authOperator, admin: true,
		tags: []string{"admin"}, summary: "Provision a tenant",
		requestBody: jsonRequestBody("ProvisionTenantRequest", true),
		responses: map[string]any{
			"2XX": jsonBodyResponse("The tenant was provisioned: 201 on create, 200 on a replay. Give exactly one of org_id and org_name; neither is a required property because required cannot express that rule.",
				refSchema("ProvisionTenantReply"), noStoreSecretHeader()),
		},
	}},
}

var adminRetentionSweepRoute = &apiRoute{
	pattern:     "/api/admin/retention/sweep",
	handlerName: "handleRetentionSweep",
	gate:        gateAdminAPIOnly,
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleRetentionSweep(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodPost, template: "/api/admin/retention/sweep", handlerName: "handleRetentionSweep",
		examplePath: "/api/admin/retention/sweep", auth: authOperator, admin: true,
		tags: []string{"admin"}, summary: "Run a retention sweep, or preview one",
		requestBody: optionalJSONRequestBody("RetentionSweepRequest"),
		responses: map[string]any{
			"2XX": jsonBodyResponse("What the sweep did or would do, per arm: 200, or 207 when one arm failed and the others ran.",
				refSchema("RetentionSweepResult"), nil),
			"403": jsonBodyResponse("The caller holds no operator credential. Nothing was changed.", refSchema("Error"), nil),
		},
	}},
}

// keysRoute is a method walk: the handler answers its own 405 with an Allow
// header, which is why the registration pattern carries no method prefix.
//
// It is the TENANT plane (cleat#3552, B2c): an operator credential cannot reach
// it, and it refuses when authentication is off.
var keysRoute = &apiRoute{
	pattern:     "/api/keys",
	handlerName: "handleKeys",
	allow:       "GET, POST",
	ops: []*apiOperation{
		{
			method: http.MethodGet, template: "/api/keys", handlerName: "handleListKeys",
			examplePath: "/api/keys", auth: authTenant, tags: []string{"keys"},
			summary: "List this tenant's API keys",
			serve:   func(s *apiServer, c *routeCall) { s.handleListKeys(c.w, c.r) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("This tenant's API keys. The exact query parameter live=true selects every enabled, unexpired key and sets live_only to true. "+
					"Other values or an omitted parameter select the newest 200 keys, including revoked and expired keys. "+
					"The database clock selects live keys and the worker clock computes status, so a near-expiry key may have an expired status in a live listing. "+
					"The listing omits secrets.",
					refSchema("KeyListWire"), map[string]any{
						"Cache-Control": noStoreHeader()["Cache-Control"],
						tenantIncarnationHeader: headerObject("The incarnation of the tenant the authenticating key resolved to, read in the key's own resolution statement and never from a later read of the tenant row. "+
							"Absent on MySQL, on a worker that predates it, and when the key's resolver reports none.", "integer", false),
					}),
			},
		},
		{
			method: http.MethodPost, template: "/api/keys", handlerName: "handleMintKey",
			examplePath: "/api/keys", auth: authTenant, tags: []string{"keys"},
			summary:     "Mint an API key",
			serve:       func(s *apiServer, c *routeCall) { s.handleMintKey(c.w, c.r) },
			requestBody: optionalJSONRequestBody("MintKeyRequest"),
			responses: map[string]any{
				"2XX": jsonBodyResponse("The minted key, including its secret -- this is the only response that carries it.",
					refSchema("MintKeyReplyWire"), noStoreSecretHeader()),
			},
		},
	},
}

// keyByIDRoute is NOT walked. Its arbitrary tails must keep answering 400 for a
// malformed key id, which a len-1 matcher would turn into 404, and it carries
// its own 405 with Allow: DELETE.
var keyByIDRoute = &apiRoute{
	pattern:     "/api/keys/",
	handlerName: "handleKeyByID",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleKeyByID(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodDelete, template: "/api/keys/{key_id}", handlerName: "handleKeyByID",
		examplePath: "/api/keys/aaaaaaaa-0000-4000-8000-000000000001", auth: authTenant,
		tags: []string{"keys"}, summary: "Revoke one of this tenant's API keys",
		responses: map[string]any{
			"2XX": jsonBodyResponse("The key was revoked, or had already been revoked.",
				refSchema("RevokeKeyReplyWire"), nil),
		},
	}},
}

var tenantPolicyRoute = &apiRoute{
	pattern:     "/api/tenant/policy",
	handlerName: "handleTenantPolicy",
	allow:       "GET, PUT",
	ops: []*apiOperation{
		{
			method: http.MethodGet, template: "/api/tenant/policy", handlerName: "handleTenantPolicyGet",
			examplePath: "/api/tenant/policy", auth: authTenant, tags: []string{"tenant-policy"},
			summary: "Read this tenant's policy",
			serve:   func(s *apiServer, c *routeCall) { s.handleTenantPolicyGet(c.w, c.r) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("This tenant's policy, its revision and the operator bounds it is held to.",
					refSchema("TenantPolicyWire"), noStoreHeader()),
			},
		},
		{
			method: http.MethodPut, template: "/api/tenant/policy", handlerName: "handleTenantPolicyPut",
			examplePath: "/api/tenant/policy", auth: authTenant, tags: []string{"tenant-policy"},
			summary:     "Write this tenant's policy",
			serve:       func(s *apiServer, c *routeCall) { s.handleTenantPolicyPut(c.w, c.r) },
			requestBody: jsonRequestBody("TenantPolicyWriteRequest", true),
			responses: map[string]any{
				"2XX": jsonBodyResponse("The policy as written.",
					refSchema("TenantPolicyWire"), noStoreHeader()),
			},
		},
	},
}

// The schedule routes are registered before the workflow routes so /api/schedules
// is not caught by /api/workflows/.
//
// schedulesSubtreeRoute resolves the store BEFORE matching (its dispatcher does
// that, so an unauthenticated request answers the store error rather than 405 or
// 404), and its three mutation arms write their responses from named handlers.
var schedulesSubtreeRoute = &apiRoute{
	pattern:     "/api/schedules/",
	handlerName: "handleSchedules",
	ops: []*apiOperation{
		{
			method: http.MethodPost, template: "/api/schedules/{name}/enable", handlerName: "handleEnableSchedule",
			examplePath: "/api/schedules/s-1/enable", auth: authTenant, tags: []string{"schedules"},
			summary: "Enable a schedule",
			match:   matchRoute(http.MethodPost, "", "enable"),
			responses: map[string]any{
				"2XX": statusOnlyResponse("The schedule is enabled."),
			},
			serve: func(s *apiServer, c *routeCall) {
				s.handleEnableSchedule(c.w, c.r, c.args[0], c.store)
			},
		},
		{
			method: http.MethodPost, template: "/api/schedules/{name}/disable", handlerName: "handleDisableSchedule",
			examplePath: "/api/schedules/s-1/disable", auth: authTenant, tags: []string{"schedules"},
			summary: "Disable a schedule",
			match:   matchRoute(http.MethodPost, "", "disable"),
			responses: map[string]any{
				"2XX": statusOnlyResponse("The schedule is disabled."),
			},
			serve: func(s *apiServer, c *routeCall) {
				s.handleDisableSchedule(c.w, c.r, c.args[0], c.store)
			},
		},
		{
			// cleat#3552 S5e. Always guarded; /enable and /disable above are untouched. The path is a literal
			// second segment, so a worker whose table lacks this entry leaves it unmatched (the family's own
			// 404 with no `guarded`), which is how a caller tells an older worker from a refusal.
			method: http.MethodPost, template: "/api/schedules/{name}/set-enabled-guarded", handlerName: "handleSetScheduleEnabledGuarded",
			examplePath: "/api/schedules/s-1/set-enabled-guarded", auth: authTenant, tags: []string{"schedules"},
			summary:     "Enable or disable a schedule, refused unless the tenant is still the incarnation the key authenticated as",
			match:       matchRoute(http.MethodPost, "", "set-enabled-guarded"),
			requestBody: jsonRequestBody("SetScheduleEnabledGuardedRequest", true),
			responses: map[string]any{
				"2XX": jsonBodyResponse("The schedule is enabled or disabled, under the tenant's incarnation lock. `status` names which; `guarded` is always true.",
					refSchema("GuardedScheduleReplyWire"), guardedIncarnationHeaders()),
				"400": jsonBodyResponse("An unknown, missing or null field, an incarnation below 1, or data after the object. Nothing was written. `guarded` is always true.",
					refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
				"403": jsonBodyResponse("`detail` is `incarnation_unauthenticated`: the key's resolution reported no incarnation, so the write cannot be guarded. Nothing was written. `guarded` is always true.",
					refSchema("GuardedErrorWire"), nil),
				"404": jsonBodyResponse("No such schedule for this tenant (`detail` is `schedule_not_found`). Nothing was written. `guarded` is always true.",
					refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
				"409": jsonBodyResponse("`detail` is `incarnation_moved`: the key and the body name different incarnations (refused before any transaction), or the tenant row, read under its lock, is not "+
					"the incarnation the key authenticated as or is gone. Nothing was written. `guarded` is always true.",
					refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
				"413": jsonBodyResponse("The body is over the route's fixed bound. `guarded` is always true.", refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
				"501": jsonBodyResponse("Nothing was written. On MySQL there is no `detail`; otherwise `detail` is `incarnation_lock_unavailable`: this worker cannot take the tenant lock where "+
					"the schedules are written (a sharded worker, or the function absent from that database). `guarded` is always true.",
					refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
			},
			serve: func(s *apiServer, c *routeCall) {
				s.handleSetScheduleEnabledGuarded(c.w, c.r, c.args[0], c.store)
			},
		},
		{
			method: http.MethodDelete, template: "/api/schedules/{name}", handlerName: "handleDeleteSchedule",
			examplePath: "/api/schedules/s-1", auth: authTenant, tags: []string{"schedules"},
			summary: "Delete a schedule",
			match:   matchRoute(http.MethodDelete, ""),
			responses: map[string]any{
				"2XX": statusOnlyResponse("The schedule is deleted."),
			},
			serve: func(s *apiServer, c *routeCall) {
				s.handleDeleteSchedule(c.w, c.r, c.args[0], c.store)
			},
		},
	},
}

// schedulesListRoute is the collection: store first, then the method. Create
// re-resolves the store today and keeps doing so.
var schedulesListRoute = &apiRoute{
	pattern:     "/api/schedules",
	handlerName: "handleSchedulesList",
	ops: []*apiOperation{
		{
			method: http.MethodGet, template: "/api/schedules", handlerName: "handleScheduleList",
			examplePath: "/api/schedules", auth: authTenant, tags: []string{"schedules"},
			summary: "List schedules",
			serve: func(s *apiServer, c *routeCall) {
				s.handleScheduleList(c.w, c.r, c.store)
			},
			responses: map[string]any{
				"2XX": jsonBodyResponse("The tenant's schedules.", refArray("ScheduleWire"), map[string]any{
					plugin.SchedulesGuardedHeader: headerObject("Present, as `true`, only on a complete 200, when this worker serves the guarded set-enabled-guarded route and the fleet-wide coverage gate admitted this read "+
						"before it and still did after it. Absent otherwise, and absent means not established, never not covered. "+
						"An observation at reply time, never proof of co-location for a deletion.", "string", false),
				}),
			},
		},
		{
			method: http.MethodPost, template: "/api/schedules", handlerName: "handleCreateSchedule",
			examplePath: "/api/schedules", auth: authTenant, tags: []string{"schedules"},
			summary: "Create a schedule",
			serve: func(s *apiServer, c *routeCall) {
				s.handleCreateSchedule(c.w, c.r)
			},
			requestBody: jsonRequestBody("ScheduleCreateRequest", true),
			responses: map[string]any{
				"2XX": jsonBodyResponse("The schedule was created. idempotent_replay is true when this was a retry of the same Idempotency-Key.",
					refSchema("ScheduleCreateReplyWire"), nil),
			},
		},
	},
}

var definitionsGetRoute = &apiRoute{
	// A method-prefixed registration: ServeMux answers a non-GET itself, which is
	// today's behaviour.
	pattern:     "GET /api/definitions",
	handlerName: "handleDefinitions",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleDefinitions(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/api/definitions", handlerName: "handleDefinitions",
		examplePath: "/api/definitions", auth: authTenant, tags: []string{"definitions"},
		summary: "List this tenant's workflow definitions",
		responses: map[string]any{
			"2XX": jsonBodyResponse("This tenant's workflow definitions, with active-instance counts and memory statistics where available.",
				refArray("WorkflowDefSummaryWire"), nil),
		},
	}},
}

var definitionsPostRoute = &apiRoute{
	pattern:     "POST /api/definitions",
	handlerName: "handleCreateDefinition",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleCreateDefinition(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodPost, template: "/api/definitions", handlerName: "handleCreateDefinition",
		examplePath: "/api/definitions", auth: authTenant, tags: []string{"definitions"},
		summary:     "Deploy a workflow definition",
		requestBody: jsonRequestBody("CreateDefRequest", true),
		responses: map[string]any{
			"2XX": anyOfBody("The definition was deployed: 201 with the created reply, or 200 with the unchanged reply when the source digest matches what is already deployed.",
				"CreateDefinitionReplyWire", "UnchangedReplyWire"),
		},
	}},
}

var installLibraryRoute = &apiRoute{
	pattern:     "POST /api/libraries/{library}/install",
	handlerName: "handleInstallLibrary",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleInstallLibrary(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodPost, template: "/api/libraries/{library}/install", handlerName: "handleInstallLibrary",
		examplePath: "/api/libraries/lib-1/install", auth: authTenant, tags: []string{"libraries"},
		summary:     "Install a published workflow library bundle",
		requestBody: jsonRequestBody("LibraryInstallRequest", true),
		responses: map[string]any{
			"2XX": jsonBodyResponse("The bundle is installed, and these are its members. capability_check is present when a member's required capability set could not be judged and the member was admitted without that check.",
				refSchema("InstallLibraryResultWire"), nil),
		},
	}},
}

var libraryInstallsRoute = &apiRoute{
	pattern:     "GET /api/library-installs",
	handlerName: "handleListLibraryInstalls",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleListLibraryInstalls(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/api/library-installs", handlerName: "handleListLibraryInstalls",
		examplePath: "/api/library-installs", auth: authTenant, tags: []string{"libraries"},
		summary: "List the library bundles this tenant holds",
		responses: map[string]any{
			"2XX": jsonBodyResponse("The library bundles this tenant holds.",
				refSchema("LibraryInstallsReplyWire"), nil),
		},
	}},
}

var librariesRoute = &apiRoute{
	pattern:     "GET /api/libraries",
	handlerName: "handleListLibraries",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleListLibraries(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/api/libraries", handlerName: "handleListLibraries",
		examplePath: "/api/libraries", auth: authTenant, tags: []string{"libraries"},
		summary: "List the published library bundles",
		responses: map[string]any{
			"2XX": jsonBodyResponse("The published library bundles the caller may install.",
				refSchema("LibraryBundlesReplyWire"), nil),
		},
	}},
}

var openAPIDocumentRoute = &apiRoute{
	// Method-less on purpose: the handler answers a non-GET itself with its own
	// 405, and a method-prefixed pattern would make that branch unreachable.
	pattern:     "/api/openapi.json",
	handlerName: "handleOpenAPIDocument",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleOpenAPIDocument(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/api/openapi.json", handlerName: "handleOpenAPIDocument",
		examplePath: "/api/openapi.json", auth: authTenant, tags: []string{"definitions"},
		summary: "The per-tenant OpenAPI document",
		responses: map[string]any{
			"2XX": refBodyResponse("The per-tenant OpenAPI document.", "OpenAPIDocumentWire", "application/json"),
		},
	}},
}

// versionsRoute is installed by engine.RegisterVersionHandler, not by a mux
// pattern of its own. Its operations live in package engine, so they carry no
// handlerName and no serve; G3 parses engine/version_handler.go's dispatch and
// requires this set to equal what it derives.
var versionsRoute = &apiRoute{
	patterns: []string{"/api/versions", "/api/versions/"},
	external: true,
	ops: []*apiOperation{
		{
			method: http.MethodGet, template: "/api/versions", examplePath: "/api/versions",
			auth: authTenant, tags: []string{"versions"}, summary: "List every version with metrics",
			responses: map[string]any{
				"2XX": jsonBodyResponse("Version metrics across every definition.",
					refSchema("VersionMetricsSummaryWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/versions/stale", examplePath: "/api/versions/stale",
			auth: authTenant, tags: []string{"versions"}, summary: "List stale version alerts",
			responses: map[string]any{
				"2XX": jsonBodyResponse("Versions that may need attention.", refArray("StaleVersionAlertWire"), nil),
			},
		},
		{
			method: http.MethodPost, template: "/api/versions/gc", examplePath: "/api/versions/gc",
			auth: authTenant, tags: []string{"versions"}, summary: "Run version garbage collection",
			responses: map[string]any{
				"2XX": jsonBodyResponse("What the sweep removed, skipped and failed on.",
					refSchema("GCResultWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/versions/{name}", examplePath: "/api/versions/wfd",
			auth: authTenant, tags: []string{"versions"},
			summary: "List one definition's versions (cannot address a definition named stale; use by-name)",
			responses: map[string]any{
				"2XX": jsonBodyResponse("One definition's deployed versions.", refArray("WorkflowDefWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/versions/by-name/{name}", examplePath: "/api/versions/by-name/wfd",
			auth: authTenant, tags: []string{"versions"},
			summary: "List one definition's versions, for any name (including stale and a name containing a slash)",
			responses: map[string]any{
				"2XX": jsonBodyResponse("One definition's deployed versions.", refArray("WorkflowDefWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/versions/by-name/{name}/tags", examplePath: "/api/versions/by-name/wfd/tags",
			auth: authTenant, tags: []string{"versions"},
			summary: "Read one definition's channel tags, whatever the exposure of its versions",
			responses: map[string]any{
				"2XX": jsonBodyResponse("Channel tag to version; {} when the definition has no tags (404: no such definition).",
					refSchema("WorkflowTagsWire"), nil),
			},
		},
		{
			method: http.MethodPost, template: "/api/versions/{name}/{version}/deprecate", examplePath: "/api/versions/wfd/1/deprecate",
			auth: authTenant, tags: []string{"versions"}, summary: "Mark a version deprecated",
			responses: map[string]any{
				"2XX": statusOnlyResponse("The version is deprecated."),
			},
		},
		{
			method: http.MethodPost, template: "/api/versions/{name}/{version}/restore", examplePath: "/api/versions/wfd/1/restore",
			auth: authTenant, tags: []string{"versions"}, summary: "Mark a version active again",
			responses: map[string]any{
				"2XX": statusOnlyResponse("The version is restored."),
			},
		},
		{
			method: http.MethodPost, template: "/api/versions/{name}/{version}/purge", examplePath: "/api/versions/wfd/1/purge",
			auth: authTenant, tags: []string{"versions"}, summary: "Delete a version permanently",
			responses: map[string]any{
				"2XX": statusOnlyResponse("The version is purged."),
			},
		},
	},
}

var instancesSubtreeRoute = &apiRoute{
	pattern:     "/api/instances/",
	handlerName: "handleInstancesRoutes",
	ops: []*apiOperation{
		{
			method: http.MethodGet, template: "/api/instances/{id}/events", handlerName: "handleGetInstanceEvents",
			examplePath: "/api/instances/RUN/events", auth: authTenant, tags: []string{"instances"},
			summary: "Paginated event history",
			match:   matchRoute(http.MethodGet, "", "events"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleGetInstanceEvents(c.w, c.r, c.args[0])
			},
			responses: map[string]any{
				"2XX": jsonBodyResponse("The run's event history, as a JSON array.",
					refArray("EventRecordWire"),
					map[string]any{
						"X-Total-Count": headerObject(
							"The number of events in the run's history, before paging.", "integer", true),
					}),
			},
		},
		{
			method: http.MethodGet, template: "/api/instances/{id}/state", handlerName: "handleGetInstanceState",
			examplePath: "/api/instances/RUN/state", auth: authTenant, tags: []string{"instances"},
			summary: "The full instance state",
			match:   matchRoute(http.MethodGet, "", "state"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleGetInstanceState(c.w, c.r, c.args[0])
			},
			responses: map[string]any{
				"2XX": jsonBodyResponse("The full instance state.",
					refSchema("WorkflowInstanceWire"), nil),
			},
		},
		{
			// The same handler as the /state operation: two documented paths, one
			// handler, which is why handlerName is metadata and not a recovered
			// function name.
			method: http.MethodGet, template: "/api/instances/{id}", handlerName: "handleGetInstanceState",
			examplePath: "/api/instances/RUN", auth: authTenant, tags: []string{"instances"},
			summary: "The full instance state, by id",
			match:   matchRoute(http.MethodGet, ""),
			serve: func(s *apiServer, c *routeCall) {
				s.handleGetInstanceState(c.w, c.r, c.args[0])
			},
			responses: map[string]any{
				"2XX": jsonBodyResponse("The full instance state.",
					refSchema("WorkflowInstanceWire"), nil),
			},
		},
	},
}

// tenantTailOperation builds one of the tenant-level operations of the
// tenant-named admin route: lifecycle tails matched on the raw tail with
// today's `hasTail && tenant != "" && tail == <literal>` precondition, and the
// bare-tenant DELETE matched on having no tail at all.
func tenantTailOperation(method, template, example, tail, handlerName, summary string, serve func(*apiServer, *routeCall)) *apiOperation {
	op := &apiOperation{
		method: method, template: template, examplePath: example,
		handlerName: handlerName, auth: authOperator, admin: true,
		tags: []string{"admin"}, summary: summary,
		stage: stageTenantTail,
		serve: serve,
	}
	if tail == "" {
		// The bare-tenant arm: matched only when there is NO tail, which is what
		// distinguishes DELETE /api/admin/tenants/T from every lifecycle tail.
		op.match = matchRoute(http.MethodDelete)
		return op
	}
	op.match = matchRoute("", tail) // method-agnostic: the handler writes its own 405
	return op
}

const adminQuotaTemplate = "/api/admin/tenants/{tenant}/quotas/{resource}"

func tenantQuotaOperation(method, summary string) *apiOperation {
	match := matchRoute(method, "quotas", "")
	return &apiOperation{
		method: method, template: adminQuotaTemplate,
		examplePath: "/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/quotas/workflow_starts",
		handlerName: "handleAdminQuota", auth: authOperator, admin: true,
		stage: stageTenantTail, tags: []string{"admin"}, summary: summary,
		match: func(method string, parts []string) ([]string, bool) {
			args, ok := match(method, parts)
			return args, ok && auth.ValidQuotaResource(args[0])
		},
		serve: func(s *apiServer, c *routeCall) { s.handleAdminQuota(c.w, c.r, c.args[0], c.args[1]) },
	}
}

// adminInstanceOperations builds the five instance operations both admin route
// families share. prefix is the family's documented path stem, so the two
// routes' templates are distinct (and the operations are distinct entries).
//
// They are authTenantOrOperator, not authOperator, in BOTH families: the
// tenant-named one lets a tenant key name itself (adminTargetStore), and the
// id-only one admits an operator credential only when --tenant-resolver=header:<name>
// put a tenant in the context (callerOwnsTarget, cleat#3559) -- otherwise an
// operator is refused 401 there. The served document renders both kinds as the
// same security value (securityFor), so this label is pinned by the inventory
// test TestTheAdminOperationsCarryTheirAuthClass, not by the document.
func adminInstanceOperations(prefix, examplePrefix string) []*apiOperation {
	return []*apiOperation{
		{
			method: http.MethodPost, template: prefix + "/{id}/force-complete", handlerName: "handleAdminForceComplete",
			examplePath: examplePrefix + "/wf-1/force-complete", auth: authTenantOrOperator, admin: true,
			tags: []string{"admin"}, summary: "Force a run to complete",
			match: matchRoute(http.MethodPost, "", "force-complete"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleAdminForceComplete(c.w, c.r, c.args[0], c.store)
			},
		},
		{
			method: http.MethodPost, template: prefix + "/{id}/force-fail", handlerName: "handleAdminForceFail",
			examplePath: examplePrefix + "/wf-1/force-fail", auth: authTenantOrOperator, admin: true,
			tags: []string{"admin"}, summary: "Force a run to fail",
			match: matchRoute(http.MethodPost, "", "force-fail"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleAdminForceFail(c.w, c.r, c.args[0], c.store)
			},
		},
		{
			method: http.MethodPost, template: prefix + "/{id}/re-replay", handlerName: "handleAdminReReplay",
			examplePath: examplePrefix + "/wf-1/re-replay", auth: authTenantOrOperator, admin: true,
			tags: []string{"admin"}, summary: "Re-replay a run",
			match: matchRoute(http.MethodPost, "", "re-replay"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleAdminReReplay(c.w, c.r, c.args[0], c.store)
			},
		},
		{
			method: http.MethodPost, template: prefix + "/{id}/reset", handlerName: "handleAdminReset",
			examplePath: examplePrefix + "/wf-1/reset", auth: authTenantOrOperator, admin: true,
			tags: []string{"admin"}, summary: "Reset a run to a step as a new run",
			match: matchRoute(http.MethodPost, "", "reset"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleAdminReset(c.w, c.r, c.args[0], c.store)
			},
		},
		{
			method: http.MethodPost, template: prefix + "/{id}/steps/{step}/resolve", handlerName: "handleAdminResolveStep",
			examplePath: examplePrefix + "/wf-1/steps/0/resolve", auth: authTenantOrOperator, admin: true,
			tags: []string{"admin"}, summary: "Record an outcome for an ambiguous step",
			match: matchRoute(http.MethodPost, "", "steps", "", "resolve"),
			parse: func(s *apiServer, c *routeCall) bool {
				// Parsed before the ownership check, so a malformed step is a 400
				// rather than a 404 that implies the workflow does not exist.
				n, err := strconv.Atoi(c.args[1])
				if err != nil || n < 0 {
					s.writeError(c.w, 400, "step must be a non-negative integer")
					return false
				}
				c.step = n
				return true
			},
			serve: func(s *apiServer, c *routeCall) {
				s.handleAdminResolveStep(c.w, c.r, c.args[0], c.step, c.store)
			},
		},
	}
}

var adminInstancesRoute = &apiRoute{
	pattern:     "/api/admin/instances/",
	handlerName: "handleAdminRoutes",
	gate:        gateAdminAPIOnly,
	ops:         adminInstanceOperations("/api/admin/instances", "/api/admin/instances"),
}

var adminTenantsSubtreeRoute = &apiRoute{
	pattern:     "/api/admin/tenants/",
	handlerName: "handleAdminRoutesForTenant",
	gate:        gateAdminAPIOnly,
	ops: append([]*apiOperation{
		tenantQuotaOperation(http.MethodGet, "Read a tenant quota"),
		tenantQuotaOperation(http.MethodPut, "Conditionally create or replace a tenant quota"),
		tenantTailOperation(http.MethodPost, "/api/admin/tenants/{tenant}/confirm",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/confirm", "confirm",
			"handleConfirmProvisionedTenant", "Confirm a provisioned tenant",
			func(s *apiServer, c *routeCall) { s.handleConfirmProvisionedTenant(c.w, c.r, c.args[0]) }),
		tenantTailOperation(http.MethodGet, "/api/admin/tenants/{tenant}/drop-plan",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/drop-plan", "drop-plan",
			"handleTenantDropPlan", "Preview what dropping a tenant would remove",
			func(s *apiServer, c *routeCall) { s.handleTenantDropPlan(c.w, c.r, c.args[0]) }),
		tenantTailOperation(http.MethodPost, "/api/admin/tenants/{tenant}/drop-checked",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/drop-checked", "drop-checked",
			"handleDropTenant", "Drop a tenant with an incarnation and audit disposition",
			func(s *apiServer, c *routeCall) { s.handleDropTenant(c.w, c.r, c.args[0], true) }),
		tenantTailOperation(http.MethodPost, "/api/admin/tenants/{tenant}/suspend",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/suspend", "suspend",
			"handleSetTenantSuspended", "Suspend a tenant",
			func(s *apiServer, c *routeCall) { s.handleSetTenantSuspended(c.w, c.r, c.args[0], true) }),
		tenantTailOperation(http.MethodPost, "/api/admin/tenants/{tenant}/resume",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/resume", "resume",
			"handleSetTenantSuspended", "Resume a suspended tenant",
			func(s *apiServer, c *routeCall) { s.handleSetTenantSuspended(c.w, c.r, c.args[0], false) }),
		tenantTailOperation(http.MethodPost, "/api/admin/tenants/{tenant}/suspend-drained",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/suspend-drained", "suspend-drained",
			"handleSuspendDrained", "Suspend a tenant only if it is drained and still the one the request describes",
			func(s *apiServer, c *routeCall) { s.handleSuspendDrained(c.w, c.r, c.args[0]) }),
		tenantTailOperation(http.MethodPost, "/api/admin/tenants/{tenant}/drop-drained",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/drop-drained", "drop-drained",
			"handleDropDrained", "Drop a drained tenant, bound to the fence and incarnation the caller read",
			func(s *apiServer, c *routeCall) { s.handleDropDrained(c.w, c.r, c.args[0]) }),
		tenantTailOperation(http.MethodPost, "/api/admin/tenants/{tenant}/resume-drained",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/resume-drained", "resume-drained",
			"handleResumeDrained", "Back out a drained suspend of the incarnation the request names",
			func(s *apiServer, c *routeCall) { s.handleResumeDrained(c.w, c.r, c.args[0]) }),
		tenantTailOperation(http.MethodPost, "/api/admin/tenants/{tenant}/recovery-key",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/recovery-key", "recovery-key",
			"handleRecoveryKey", "Mint a recovery key for a locked-out tenant",
			func(s *apiServer, c *routeCall) { s.handleRecoveryKey(c.w, c.r, c.args[0]) }),
		tenantTailOperation(http.MethodDelete, "/api/admin/tenants/{tenant}/tombstone",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/tombstone", "tombstone",
			"handleDeleteTombstone", "Delete a dropped tenant's tombstone",
			func(s *apiServer, c *routeCall) { s.handleDeleteTombstone(c.w, c.r, c.args[0]) }),
		tenantTailOperation(http.MethodDelete, "/api/admin/tenants/{tenant}",
			"/api/admin/tenants/00000000-0000-4000-8000-0000000000aa", "",
			"handleDropTenant", "Drop a tenant",
			func(s *apiServer, c *routeCall) { s.handleDropTenant(c.w, c.r, c.args[0], false) }),
	}, adminInstanceOperations("/api/admin/tenants/{tenant}/instances", "/api/admin/tenants/00000000-0000-4000-8000-0000000000aa/instances")...),
}

var pluginsRoute = &apiRoute{
	pattern: "/api/plugins",
	when:    func(s *apiServer) bool { return s.plugins != nil },
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.plugins.ServeHTTP(w, r)
	},
	why: "registers the plugin router when the binary loaded plugins; contributed patterns are runtime variables, so there are no operations to document",
}

var spaRoute = &apiRoute{
	pattern: "/",
	when:    func(s *apiServer) bool { return s.spa != nil },
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		apiAware404(s.spa).ServeHTTP(w, r)
	},
	why: "the single-page-app catch-all, registered only when the binary embeds a UI; it serves no API operation",
}

// guardedIncarnationHeaders is the one response header every guarded route reply carries when the key resolved to an incarnation: the key's own, never a later read of the tenant row.
func guardedIncarnationHeaders() map[string]any {
	return map[string]any{
		tenantIncarnationHeader: headerObject("The incarnation of the tenant the authenticating key resolved to, read in the key's own resolution statement and never from a later read of the tenant row. "+
			"Absent on MySQL, on a worker that predates it, and when the key's resolver reports none.", "integer", false),
	}
}
