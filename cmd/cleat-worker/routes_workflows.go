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
			responses: map[string]any{
				"2XX": jsonBodyResponse("One page of the change feed (200): the changed runs and the "+
					"cursor for the next page.", refSchema("ChangeFeedPageWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}", handlerName: "handleGetWorkflow",
			examplePath: "/api/workflows/RUN", auth: authTenant,
			tags: []string{"workflows"}, summary: "Get a run",
			match: matchRoute(http.MethodGet, ""),
			serve: func(s *apiServer, c *routeCall) { s.handleGetWorkflow(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The run (200), or one published state key. The branch is "+
					"`key := q.Get(\"key\"); key != \"\"`, so an EMPTY ?key= returns the whole run and "+
					"only a non-empty ?key= returns {key, value}. The key variant may carry "+
					"X-State-Version, which is why it is documented optional; the run itself sets no "+
					"response header.",
					anyOfSchemas("WorkflowInstanceWire", "QueryStateKeyWire"),
					map[string]any{
						"X-State-Version": headerObject("The run's published-state version at the "+
							"moment the key was read. Sent only on the ?key= variant, and only when the "+
							"store keeps a version.", "integer", false),
					}),
			},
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
			responses: map[string]any{
				"2XX": jsonBodyResponse("The signal was accepted (200). `status` says what happened to "+
					"it; `run_status`/`detail` appear when the target run is settled but re-drivable, "+
					"and `workflow_id`/`forwarded_from` when the signal was forwarded to the end of a "+
					"continued run.", refSchema("SignalReplyWire"), nil),
			},
			// The WHOLE requestBody object, emitted verbatim by the renderer.
			// required:true because decodeJSONBody refuses an absent body
			// (server.go), and signal_name is the only key the handler insists
			// on: it 400s an empty signal_name and accepts an empty payload
			// (handleSignal). The shape is SignalRequest, and the handler
			// decodes into that very type, so this $ref and the code cannot
			// drift apart. child D's fixtures type-check against it.
			requestBody: jsonRequestBody("SignalRequest", true),
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/cancel", handlerName: "handleCancel",
			examplePath: "/api/workflows/RUN/cancel", auth: authTenant,
			tags: []string{"workflows"}, summary: "Cancel a run",
			match: matchRoute(http.MethodPost, "", "cancel"),
			serve: func(s *apiServer, c *routeCall) { s.handleCancel(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The cancellation was requested or performed (200). "+
					"`status` names the outcome; `workflow_id`/`forwarded_from` appear when the verb "+
					"was forwarded to the end of a continued run.",
					refSchema("SettleReplyWire"), nil),
			},
			requestBody: jsonRequestBody("CancelRequest", true),
		},
		{
			// cleat#3552 S5c-1. Always guarded; /cancel above is untouched. The path is a literal second
			// segment, so a worker whose table lacks this entry leaves it unmatched (a 404 with no
			// `guarded`), which is how a caller tells an older worker from a refusal.
			method: http.MethodPost, template: "/api/workflows/{id}/cancel-guarded", handlerName: "handleCancelGuarded",
			examplePath: "/api/workflows/RUN/cancel-guarded", auth: authTenant,
			tags: []string{"workflows"}, summary: "Cancel a run, refused unless the tenant is still the incarnation the key authenticated as, and refusing a run in its defer phase or a suspended tenant's",
			match: matchRoute(http.MethodPost, "", "cancel-guarded"),
			serve: func(s *apiServer, c *routeCall) { s.handleCancelGuarded(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The cancellation was requested or performed (200), exactly as `/cancel` "+
					"does it. `status` names the outcome; `workflow_id`/`forwarded_from` appear when the verb "+
					"was forwarded to the end of a continued run. `guarded` is always true.",
					refSchema("GuardedSettleReplyWire"), guardedIncarnationHeaders()),
				"400": jsonBodyResponse("An unknown, missing or null field, an incarnation below 1, or data after the object. "+
					"Nothing was written. `guarded` is always true.", refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
				"403": jsonBodyResponse("`detail` is `incarnation_unauthenticated`: the key's resolution reported no incarnation "+
					"(a worker without `--require-auth` has no key), so the cancel cannot be guarded. Nothing was written. `guarded` is always true.",
					refSchema("GuardedErrorWire"), nil),
				"404": jsonBodyResponse("No such run, a run of another tenant's, or an internal run: one body for "+
					"all three. `guarded` is always true.", refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
				"409": jsonBodyResponse("Refused, and nothing was written. `detail` is `incarnation_moved` (the key and the body "+
					"name different incarnations, refused before any transaction, or the tenant row, read under its lock, is "+
					"not the incarnation the key authenticated as or is gone), `state_conflict` (the run is "+
					"settled), `defer_phase_in_progress` (the run is `terminating`, or a claimed defer segment "+
					"is running) or `tenant_suspended`. `guarded` is always true.",
					refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
				"413": jsonBodyResponse("The body is over the signal body bound. `guarded` is always true.", refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
				"501": jsonBodyResponse("Nothing was written. On MySQL there is no `detail`; otherwise `detail` is "+
					"`incarnation_lock_unavailable`: this worker cannot take the tenant lock where the run is "+
					"(a sharded worker, or the function absent from that database). `guarded` is always true.",
					refSchema("GuardedErrorWire"), guardedIncarnationHeaders()),
			},
			requestBody: jsonRequestBody("CancelGuardedRequest", true),
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/retry", handlerName: "handleWorkflowRetry",
			examplePath: "/api/workflows/RUN/retry", auth: authTenant,
			tags: []string{"workflows"}, summary: "Retry a dead-lettered run",
			match: matchRoute(http.MethodPost, "", "retry"),
			serve: func(s *apiServer, c *routeCall) { s.handleWorkflowRetry(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The dead-lettered run was re-driven (200). The handler decodes "+
					"no request body, so this operation documents none.",
					refSchema("RetryReplyWire"), nil),
			},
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
			// Hand-built rather than jsonBodyResponse: the media type is not
			// JSON. The event payloads are prose here, and SSEStream's own doc
			// comment says that prose is what stands in for a schema -- no test
			// can red a drift in it.
			responses: map[string]any{
				"2XX": map[string]any{
					"description": "A text/event-stream (200). Each event is one `event:`/`data:` " +
						"block: `attached` {workflow_id, generation, status, live, transport, resumed, " +
						"durable_only}; `chunk` {step, index, content, finish, replay, stream_start, " +
						"durable, plugin?, func?}; `gap` {from, to, message} when history compaction " +
						"removed chunks; `end` {reason} when the stream is over; and `lagged`/`error` " +
						"{message}.",
					"content": map[string]any{
						"text/event-stream": map[string]any{"schema": refSchema("SSEStream")},
					},
					"headers": map[string]any{
						"Cache-Control": headerObject("no-cache: the stream must not be cached.", "string", true),
						"Connection":    headerObject("keep-alive: the connection stays open while events are written.", "string", true),
						"X-Accel-Buffering": headerObject("no: a buffering reverse proxy must forward each "+
							"event as it is written.", "string", true),
					},
				},
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/query", handlerName: "handleGetQueryState",
			examplePath: "/api/workflows/RUN/query?key=k", auth: authTenant,
			tags: []string{"workflows"}, summary: "Read published query state",
			match: matchRoute(http.MethodGet, "", "query"),
			serve: func(s *apiServer, c *routeCall) { s.handleGetQueryState(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The run's published state (200). With NO ?key parameter at "+
					"all it is the whole map under `state`; with ?key= it is that one key's {key, value}. "+
					"The branch is `Has(\"key\")`, so an EMPTY ?key= reads the empty key -- the opposite "+
					"of GET /api/workflows/{id}, which returns the run. X-State-Version is sent only "+
					"when the store keeps a version.",
					anyOfSchemas("QueryStateKeyWire", "QueryStateMapWire"),
					map[string]any{
						"X-State-Version": headerObject("The run's published-state version at the "+
							"moment the state was read. Sent only when the store keeps a version.",
							"integer", false),
					}),
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/dag", handlerName: "handleGetDAG",
			examplePath: "/api/workflows/RUN/dag", auth: authTenant,
			tags: []string{"workflows"}, summary: "Read the run's DAG",
			match: matchRoute(http.MethodGet, "", "dag"),
			serve: func(s *apiServer, c *routeCall) { s.handleGetDAG(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The run's DAG (200): the stored DAG specification plus the run "+
					"it belongs to.", refSchema("DAGWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/promises", handlerName: "handleListPromises",
			examplePath: "/api/workflows/RUN/promises", auth: authTenant,
			tags: []string{"promises"}, summary: "List a run's promises",
			match: matchRoute(http.MethodGet, "", "promises"),
			serve: func(s *apiServer, c *routeCall) { s.handleListPromises(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The run's promises (200), as a JSON array; an empty list is "+
					"[] rather than null.", refArray("PromiseInfoWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/promises/{promise_id}", handlerName: "handleGetPromise",
			examplePath: "/api/workflows/RUN/promises/P", auth: authTenant,
			tags: []string{"promises"}, summary: "Read a promise",
			match: matchRoute(http.MethodGet, "", "promises", ""),
			serve: func(s *apiServer, c *routeCall) {
				s.handleGetPromise(c.w, c.r, c.args[0], c.args[1])
			},
			responses: map[string]any{
				"2XX": jsonBodyResponse("The promise (200). A pending promise carries X-Run-Status "+
					"when the store can read the run, which is why the header is documented optional.",
					refSchema("PromiseInfoWire"),
					map[string]any{
						"X-Run-Status": headerObject("The run's status, read when the promise is still "+
							"pending and the store can read the run.", "string", false),
					}),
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
			responses: map[string]any{
				"2XX": jsonBodyResponse("The promise was resolved (200).", refSchema("StatusReplyWire"), nil),
			},
			requestBody: jsonRequestBody("PromiseResolveRequest", true),
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/promises/{promise_id}/reject", handlerName: "handleRejectPromise",
			examplePath: "/api/workflows/RUN/promises/P/reject", auth: authTenant,
			tags: []string{"promises"}, summary: "Reject a promise",
			match: matchRoute(http.MethodPost, "", "promises", "", "reject"),
			serve: func(s *apiServer, c *routeCall) {
				s.handleRejectPromise(c.w, c.r, c.args[0], c.args[1])
			},
			responses: map[string]any{
				"2XX": jsonBodyResponse("The promise was rejected (200).", refSchema("StatusReplyWire"), nil),
			},
			requestBody: jsonRequestBody("PromiseRejectRequest", true),
		},
		{
			method: http.MethodGet, template: "/api/workflows/{name}/routing", handlerName: "handleListRoutingRules",
			examplePath: "/api/workflows/DEF/routing", auth: authTenant,
			tags: []string{"routing"}, summary: "List a definition's routing rules",
			match: matchRoute(http.MethodGet, "", "routing"),
			serve: func(s *apiServer, c *routeCall) { s.handleListRoutingRules(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The definition's routing rules (200), as a JSON array; an empty "+
					"table is [] rather than null.", refArray("RoutingRuleWire"), nil),
			},
		},
		{
			method: http.MethodPost, template: "/api/workflows/{name}/routing", handlerName: "handleSetRoutingRule",
			examplePath: "/api/workflows/DEF/routing", auth: authTenant,
			tags: []string{"routing"}, summary: "Set a definition's routing rule",
			match: matchRoute(http.MethodPost, "", "routing"),
			serve: func(s *apiServer, c *routeCall) { s.handleSetRoutingRule(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The routing rule as stored (201).",
					refSchema("RoutingWriteReplyWire"), nil),
			},
			requestBody: jsonRequestBody("RoutingRuleRequest", true),
		},
		{
			method: http.MethodDelete, template: "/api/workflows/{name}/routing/{rule_id}", handlerName: "handleRemoveRoutingRule",
			examplePath: "/api/workflows/DEF/routing/RID", auth: authTenant,
			tags: []string{"routing"}, summary: "Remove a routing rule",
			match: matchRoute(http.MethodDelete, "", "routing", ""),
			serve: func(s *apiServer, c *routeCall) {
				s.handleRemoveRoutingRule(c.w, c.r, c.args[0], c.args[1])
			},
			responses: map[string]any{
				"2XX": jsonBodyResponse("The routing rule was removed (200).", refSchema("StatusReplyWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{name}/tags", handlerName: "handleListWorkflowTags",
			examplePath: "/api/workflows/DEF/tags", auth: authTenant,
			tags: []string{"tags"}, summary: "List a definition's tags",
			match: matchRoute(http.MethodGet, "", "tags"),
			serve: func(s *apiServer, c *routeCall) { s.handleListWorkflowTags(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The definition's tags (200), as an object mapping tag name to "+
					"version; no tags is {} rather than null.", refSchema("WorkflowTagsWire"), nil),
			},
		},
		{
			method: http.MethodPut, template: "/api/workflows/{name}/tags", handlerName: "handleSetWorkflowTag",
			examplePath: "/api/workflows/DEF/tags", auth: authTenant,
			tags: []string{"tags"}, summary: "Set a definition's tag",
			match: matchRoute(http.MethodPut, "", "tags"),
			serve: func(s *apiServer, c *routeCall) { s.handleSetWorkflowTag(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The tag now points at that version (200).",
					refSchema("TagWriteReplyWire"), nil),
			},
			requestBody: jsonRequestBody("TagSetRequest", true),
		},
		{
			method: http.MethodDelete, template: "/api/workflows/{name}/tags/{tag}", handlerName: "handleRemoveWorkflowTag",
			examplePath: "/api/workflows/DEF/tags/T", auth: authTenant,
			tags: []string{"tags"}, summary: "Remove a tag",
			match: matchRoute(http.MethodDelete, "", "tags", ""),
			serve: func(s *apiServer, c *routeCall) {
				s.handleRemoveWorkflowTag(c.w, c.r, c.args[0], c.args[1])
			},
			responses: map[string]any{
				"2XX": jsonBodyResponse("The tag was removed (200).", refSchema("StatusReplyWire"), nil),
			},
		},
		{
			method: http.MethodGet, template: "/api/workflows/{id}/allowed-signals", handlerName: "handleGetAllowedSignals",
			examplePath: "/api/workflows/RUN/allowed-signals", auth: authTenant,
			tags: []string{"signals"}, summary: "Read a run's allowed signals",
			match: matchRoute(http.MethodGet, "", "allowed-signals"),
			serve: func(s *apiServer, c *routeCall) { s.handleGetAllowedSignals(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The callers allowed to signal this run (200), always a JSON "+
					"array -- an unset column reads back as [] so a client can tell \"denies everyone\" "+
					"from \"missing\".", refSchema("AllowedSignalsWire"), nil),
			},
		},
		{
			method: http.MethodPut, template: "/api/workflows/{id}/allowed-signals", handlerName: "handleSetAllowedSignals",
			examplePath: "/api/workflows/RUN/allowed-signals", auth: authTenant,
			tags: []string{"signals"}, summary: "Write a run's allowed signals",
			match: matchRoute(http.MethodPut, "", "allowed-signals"),
			serve: func(s *apiServer, c *routeCall) { s.handleSetAllowedSignals(c.w, c.r, c.args[0]) },
			responses: map[string]any{
				"2XX": jsonBodyResponse("The list as now stored (200). The reply echoes what was sent, "+
					"including null for an explicit JSON null.", refSchema("AllowedSignalsWire"), nil),
			},
			requestBody: jsonRequestBody("AllowedSignalsRequest", true),
		},
		{
			method: http.MethodPost, template: "/api/workflows/{id}/update/{name}", handlerName: "handleWorkflowUpdate",
			examplePath: "/api/workflows/RUN/update/U", auth: authTenant,
			tags: []string{"workflows"}, summary: "Update a run",
			match: matchRoute(http.MethodPost, "", "update", ""),
			serve: func(s *apiServer, c *routeCall) {
				s.handleWorkflowUpdate(c.w, c.r, c.args[0], c.args[1])
			},
			responses: map[string]any{
				"2XX": jsonBodyResponse("The update was accepted (202) and a promise tracks its "+
					"outcome; poll GET /api/workflows/{id}/promises/{promise_id}.",
					refSchema("UpdateReplyWire"), nil),
			},
			// The body is an OPAQUE payload, not JSON: the handler reads raw bytes
			// (readBody, not decodeJSONBody) and treats an empty body as {}. It is
			// the family's one request body with no component $ref, and the
			// slot-$ref test names the exemption.
			requestBody: opaqueRequestBody("The update payload, passed through as opaque bytes " +
				"rather than parsed as JSON. An empty body is accepted and delivered as {}."),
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
						"An opaque cursor for the next page. Sent only when the request asked for a "+
							"cursor order (created_at or state.<key>) and the returned page is full.",
						"string", false),
				}),
			"400": jsonBodyResponse("Invalid listing parameters, an invalid cursor, or an undeclared state order key.", refSchema("Error"), nil),
			"422": jsonBodyResponse("The requested state order is unavailable under encryption or on an ineligible shard, or the page exceeds the published state budget.", refSchema("Error"), nil),
			"503": jsonBodyResponse("The listing could not establish eligibility or complete the page.", refSchema("Error"),
				map[string]any{"Retry-After": headerObject("Seconds to wait before retrying, if supplied.", "integer", false)}),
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
			responses: map[string]any{
				"2XX": jsonBodyResponse("A new run was created from the dead-lettered one (201), plus "+
					"the standard replay flag. The handler decodes no request body, so this operation "+
					"documents none.", refSchema("ReprocessReplyWire"), nil),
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
			responses: map[string]any{
				"2XX": jsonBodyResponse("The run was terminated (200). `status` names the outcome; "+
					"`workflow_id`/`forwarded_from` appear when the verb was forwarded to the end of a "+
					"continued run.", refSchema("SettleReplyWire"), nil),
			},
			// required:false and an optional `reason`, because an ABSENT body is a
			// supported call: the handler decodes with decodeOptionalJSONBody
			// (cleat#1337), so a terminate with no reason at all is a 200.
			requestBody: jsonRequestBody("TerminateDeadLetterRequestWire", false),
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
