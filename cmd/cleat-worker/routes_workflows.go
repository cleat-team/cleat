package main

// The workflow, instance and dead-letter route entries.
//
// THE ORDER OF workflowsSubtreeRoute.ops IS LOAD-BEARING. matchOperation takes
// the first operation that accepts a request, and two of today's arms are
// order-sensitive: "changes" must be offered before the {id} catch-all, or the
// change feed is served as a run id; and promises/{p} (three parts) before
// promises/{p}/resolve|reject (four). The order here is the order of the switch
// this replaces.

import "net/http"

// cleat#1986 slice 2b: where an `internal` workflow definition stops being
// reachable, and where it deliberately does not.
//
// IN, enforced by the handlers behind these operations: every /api/workflows/...
// route, the runs list, GET /api/definitions, /api/openapi.json, and
// /api/instances/... . An internal definition answers the SAME 404 a route gives
// for a workflow that does not exist, so its existence is not disclosed; the
// collection routes OMIT it instead, because a list is not addressing one member.
//
// OUT, on purpose, and these are decisions rather than omissions:
//   - /api/admin/* and /api/dead-letters* -- operator surfaces. An operator must
//     still read an internal run's history, reach its DLQ entry and cancel it.
//     Exposure governs ingress, not administration, and a guard here would
//     strand exactly the runs it exists to rescue.
//   - /api/schedules* -- a schedule references a definition BY NAME, so a
//     schedule for an internal definition discloses that name. Deliberately not
//     filtered: a cron-triggered internal workflow is legitimate and arguably
//     should have a schedule, so the fix may be to hide the name rather than the
//     schedule. Filed as cleat#3001, which is the general form -- an internal
//     definition's NAME is still disclosed on routes that do not address a
//     workflow, /metrics among them.
var workflowsSubtreeRoute = &apiRoute{
	pattern:     "/api/workflows/",
	handlerName: "handleWorkflows",
	ops: []*apiOperation{
		{
			method: http.MethodGet, template: "/api/workflows/changes", handlerName: "handleChangeFeed",
			examplePath: "/api/workflows/changes?def_name=DEF&after=latest", auth: authTenant,
			tags: []string{"workflows"}, summary: "Read the change feed",
			match: matchRoute(http.MethodGet, "changes"),
			serve: func(s *apiServer, c *routeCall) { s.handleChangeFeed(c.w, c.r) },
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}", handlerName: "handleGetWorkflow",
			examplePath: "/api/workflows/RUN", auth: authTenant,
			tags: []string{"workflows"}, summary: "Get a run",
			match: matchRoute(http.MethodGet, ""),
			serve: func(s *apiServer, c *routeCall) { s.handleGetWorkflow(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodPost, template: "/api/workflows/{name}/start", handlerName: "handleStartWorkflow",
			examplePath: "/api/workflows/DEF/start", auth: authTenant,
			tags: []string{"workflows"}, summary: "Start a definition",
			dynamicFamily: true,
			match:         matchRoute(http.MethodPost, "", "start"),
			serve:         func(s *apiServer, c *routeCall) { s.handleStartWorkflow(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/signal", handlerName: "handleSignal",
			examplePath: "/api/workflows/RUN/signal", auth: authTenant,
			tags: []string{"workflows"}, summary: "Signal a run",
			match: matchRoute(http.MethodPost, "", "signal"),
			serve: func(s *apiServer, c *routeCall) { s.handleSignal(c.w, c.r, c.args[0]) },
			// The WHOLE requestBody object, emitted verbatim by the renderer.
			// required:true because decodeJSONBody refuses an absent body
			// (server.go), and signal_name is the only key the handler insists
			// on: it 400s an empty signal_name and accepts an empty payload
			// (server.go's handleSignal). payload is declared optional rather
			// than required-with-a-zero-value for that reason.
			requestBody: map[string]any{
				"required": true,
				"content": map[string]any{
					"application/json": map[string]any{
						"schema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"signal_name": map[string]any{"type": "string"},
								"payload":     map[string]any{"type": "string"},
							},
							"required": []string{"signal_name"},
						},
					},
				},
			},
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/cancel", handlerName: "handleCancel",
			examplePath: "/api/workflows/RUN/cancel", auth: authTenant,
			tags: []string{"workflows"}, summary: "Cancel a run",
			match: matchRoute(http.MethodPost, "", "cancel"),
			serve: func(s *apiServer, c *routeCall) { s.handleCancel(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/retry", handlerName: "handleWorkflowRetry",
			examplePath: "/api/workflows/RUN/retry", auth: authTenant,
			tags: []string{"workflows"}, summary: "Retry a dead-lettered run",
			match: matchRoute(http.MethodPost, "", "retry"),
			serve: func(s *apiServer, c *routeCall) { s.handleWorkflowRetry(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/terminal", handlerName: "handleGetTerminalRun",
			examplePath: "/api/workflows/RUN/terminal", auth: authTenant,
			tags: []string{"workflows"}, summary: "The terminal run of a continuation chain",
			match: matchRoute(http.MethodGet, "", "terminal"),
			serve: func(s *apiServer, c *routeCall) { s.handleGetTerminalRun(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The run at the end of the continuation chain.",
					refSchema("WorkflowInstanceWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/history", handlerName: "handleGetHistory",
			examplePath: "/api/workflows/RUN/history", auth: authTenant,
			tags: []string{"workflows"}, summary: "A run's event history",
			match: matchRoute(http.MethodGet, "", "history"),
			serve: func(s *apiServer, c *routeCall) { s.handleGetHistory(c.w, c.r, c.args[0]) },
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
			method: http.MethodGet, template: "/api/workflows/{id}/stream", handlerName: "handleStreamWorkflow",
			examplePath: "/api/workflows/RUN/stream", auth: authTenant,
			tags: []string{"workflows"}, summary: "Stream a run's plugin chunks (SSE)",
			match: matchRoute(http.MethodGet, "", "stream"),
			serve: func(s *apiServer, c *routeCall) { s.handleStreamWorkflow(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/query", handlerName: "handleGetQueryState",
			examplePath: "/api/workflows/RUN/query?key=k", auth: authTenant,
			tags: []string{"workflows"}, summary: "Read published query state",
			match: matchRoute(http.MethodGet, "", "query"),
			serve: func(s *apiServer, c *routeCall) { s.handleGetQueryState(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/dag", handlerName: "handleGetDAG",
			examplePath: "/api/workflows/RUN/dag", auth: authTenant,
			tags: []string{"workflows"}, summary: "Read the run's DAG",
			match: matchRoute(http.MethodGet, "", "dag"),
			serve: func(s *apiServer, c *routeCall) { s.handleGetDAG(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/promises", handlerName: "handleListPromises",
			examplePath: "/api/workflows/RUN/promises", auth: authTenant,
			tags: []string{"promises"}, summary: "List a run's promises",
			match: matchRoute(http.MethodGet, "", "promises"),
			serve: func(s *apiServer, c *routeCall) { s.handleListPromises(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/promises/{promise_id}", handlerName: "handleGetPromise",
			examplePath: "/api/workflows/RUN/promises/P", auth: authTenant,
			tags: []string{"promises"}, summary: "Read a promise",
			match: matchRoute(http.MethodGet, "", "promises", ""),
			serve: func(s *apiServer, c *routeCall) {
				s.handleGetPromise(c.w, c.r, c.args[0], c.args[1])
			},
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/promises/{promise_id}/resolve", handlerName: "handleResolvePromise",
			examplePath: "/api/workflows/RUN/promises/P/resolve", auth: authTenant,
			tags: []string{"promises"}, summary: "Resolve a promise",
			match: matchRoute(http.MethodPost, "", "promises", "", "resolve"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleResolvePromise(c.w, c.r, c.args[0], c.args[1])
			},
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/promises/{promise_id}/reject", handlerName: "handleRejectPromise",
			examplePath: "/api/workflows/RUN/promises/P/reject", auth: authTenant,
			tags: []string{"promises"}, summary: "Reject a promise",
			match: matchRoute(http.MethodPost, "", "promises", "", "reject"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleRejectPromise(c.w, c.r, c.args[0], c.args[1])
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{name}/routing", handlerName: "handleListRoutingRules",
			examplePath: "/api/workflows/DEF/routing", auth: authTenant,
			tags: []string{"routing"}, summary: "List a definition's routing rules",
			match: matchRoute(http.MethodGet, "", "routing"),
			serve: func(s *apiServer, c *routeCall) { s.handleListRoutingRules(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodPost, template: "/api/workflows/{name}/routing", handlerName: "handleSetRoutingRule",
			examplePath: "/api/workflows/DEF/routing", auth: authTenant,
			tags: []string{"routing"}, summary: "Set a definition's routing rule",
			match: matchRoute(http.MethodPost, "", "routing"),
			serve: func(s *apiServer, c *routeCall) { s.handleSetRoutingRule(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodDelete, template: "/api/workflows/{name}/routing/{rule_id}", handlerName: "handleRemoveRoutingRule",
			examplePath: "/api/workflows/DEF/routing/RID", auth: authTenant,
			tags: []string{"routing"}, summary: "Remove a routing rule",
			match: matchRoute(http.MethodDelete, "", "routing", ""),
			serve: func(s *apiServer, c *routeCall) {
				s.handleRemoveRoutingRule(c.w, c.r, c.args[0], c.args[1])
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{name}/tags", handlerName: "handleListWorkflowTags",
			examplePath: "/api/workflows/DEF/tags", auth: authTenant,
			tags: []string{"tags"}, summary: "List a definition's tags",
			match: matchRoute(http.MethodGet, "", "tags"),
			serve: func(s *apiServer, c *routeCall) { s.handleListWorkflowTags(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodPut, template: "/api/workflows/{name}/tags", handlerName: "handleSetWorkflowTag",
			examplePath: "/api/workflows/DEF/tags", auth: authTenant,
			tags: []string{"tags"}, summary: "Set a definition's tag",
			match: matchRoute(http.MethodPut, "", "tags"),
			serve: func(s *apiServer, c *routeCall) { s.handleSetWorkflowTag(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodDelete, template: "/api/workflows/{name}/tags/{tag}", handlerName: "handleRemoveWorkflowTag",
			examplePath: "/api/workflows/DEF/tags/T", auth: authTenant,
			tags: []string{"tags"}, summary: "Remove a tag",
			match: matchRoute(http.MethodDelete, "", "tags", ""),
			serve: func(s *apiServer, c *routeCall) {
				s.handleRemoveWorkflowTag(c.w, c.r, c.args[0], c.args[1])
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/allowed-signals", handlerName: "handleGetAllowedSignals",
			examplePath: "/api/workflows/RUN/allowed-signals", auth: authTenant,
			tags: []string{"signals"}, summary: "Read a run's allowed signals",
			match: matchRoute(http.MethodGet, "", "allowed-signals"),
			serve: func(s *apiServer, c *routeCall) { s.handleGetAllowedSignals(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodPut, template: "/api/workflows/{id}/allowed-signals", handlerName: "handleSetAllowedSignals",
			examplePath: "/api/workflows/RUN/allowed-signals", auth: authTenant,
			tags: []string{"signals"}, summary: "Write a run's allowed signals",
			match: matchRoute(http.MethodPut, "", "allowed-signals"),
			serve: func(s *apiServer, c *routeCall) { s.handleSetAllowedSignals(c.w, c.r, c.args[0]) },
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/update/{name}", handlerName: "handleWorkflowUpdate",
			examplePath: "/api/workflows/RUN/update/U", auth: authTenant,
			tags: []string{"workflows"}, summary: "Update a run",
			match: matchRoute(http.MethodPost, "", "update", ""),
			serve: func(s *apiServer, c *routeCall) {
				s.handleWorkflowUpdate(c.w, c.r, c.args[0], c.args[1])
			},
		},
	},
}

var workflowsListRoute = &apiRoute{
	pattern:     "/api/workflows",
	handlerName: "handleWorkflowsList",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleWorkflowsList(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/api/workflows", handlerName: "handleWorkflowsList",
		examplePath: "/api/workflows", auth: authTenant, tags: []string{"workflows"},
		summary: "List runs",
		responses: map[string]any{
			"2XX": jsonBodyResponse("The caller tenant's runs, as a JSON array.",
				refArray("WorkflowInstanceWire"),
				map[string]any{
					"X-Total-Count": headerObject(
						"The number of runs matching the request, before paging.", "integer", true),
					"X-Next-Cursor": headerObject(
						"An opaque cursor for the next page. Sent only when the request asked for an "+
							"order (order_by=created_at) and the returned page is full; absent otherwise.",
						"string", false),
				}),
		},
	}},
}

var deadLettersSubtreeRoute = &apiRoute{
	pattern:     "/api/dead-letters/",
	handlerName: "handleDeadLetters",
	ops: []*apiOperation{
		{
			method: http.MethodPost, template: "/api/dead-letters/{id}/reprocess", handlerName: "handleDeadLetterReprocess",
			examplePath: "/api/dead-letters/wf-1/reprocess", auth: authTenant,
			tags: []string{"dead-letters"}, summary: "Re-drive a dead-lettered run",
			match: matchRoute(http.MethodPost, "", "reprocess"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleDeadLetterReprocess(c.w, c.r, c.args[0])
			},
		},
		{
			method: http.MethodPost, template: "/api/dead-letters/{id}/terminate", handlerName: "handleDeadLetterTerminate",
			examplePath: "/api/dead-letters/wf-1/terminate", auth: authTenant,
			tags: []string{"dead-letters"}, summary: "Terminate a dead-lettered run",
			match: matchRoute(http.MethodPost, "", "terminate"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleDeadLetterTerminate(c.w, c.r, c.args[0])
			},
		},
	},
}

var deadLettersListRoute = &apiRoute{
	pattern:     "/api/dead-letters",
	handlerName: "handleDeadLettersList",
	serve: func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		s.handleDeadLettersList(w, r)
	},
	ops: []*apiOperation{{
		method: http.MethodGet, template: "/api/dead-letters", handlerName: "handleDeadLettersList",
		examplePath: "/api/dead-letters", auth: authTenant, tags: []string{"dead-letters"},
		summary: "List dead-lettered runs",
		responses: map[string]any{
			"2XX": jsonBodyResponse("The caller tenant's dead-lettered runs, as a JSON array.",
				refArray("WorkflowInstanceWire"),
				map[string]any{
					"X-Total-Count": headerObject(
						"The number of dead-lettered runs, before paging.", "integer", true),
				}),
		},
	}},
}
