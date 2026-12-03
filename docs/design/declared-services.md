# Operator-declared services a workflow can call (cleat#4515)

**Status: Proposal.** A maintainer reads it and decides afterwards. Nothing here is built.

Written 2026-12-03, code read on `develop` at `702cd32f`.

---

## 1. Questions a maintainer must answer

Every open question in this document is a row here, each with a recommendation and the section that argues it. A reader of this table alone can decide.

| # | Question | Recommended answer | § |
|---|---|---|---|
| 1 | Is a registry already built? | A boot-time **flag** registry (`--service-endpoints`) and its egress guard are built and documented. A database registry is not. Design only the gaps listed in §3. | 3 |
| 2 | Where does the declaration (name to address) live? | In an optional `--services-file`, which **carries the address** and the per-service fields. The released flag stays as the legacy form. Both feed **one** map that all three callers read; the same name in both is refused at boot. A database table is a later slice, built only on demand. | 4 |
| 3 | Must workers agree on declarations? | Yes, because a missing declaration already records a permanent failure in the run (fact 23), so the change-feed reasoning applies. In v1 the worker logs a hash of its resolved services set (grant mode included) at boot, and the documentation says every worker serving a tenant must carry the same declarations. The boot log is the only v1 mechanism; a hash on the worker row is deferred to S6. | 4 |
| 4 | Where does a tenant grant live, and how fresh is a decision? | In the database, managed by `cleatctl` beside the egress grants. Read through a 30 s cache in which **a refusal is never taken from the cache**, only from a fresh read. A grant takes effect on the next call on every worker; a revoke reaches every worker within one TTL, the window egress documents. | 4 |
| 5 | What is the default for a service no grant names, and for a tenantless call? | Default-deny for every service declared in `--services-file`, as egress is today; each file entry carries a **mandatory** `grants: required\|open` field, so a deployment that cannot grant (no tenant in the call) can still say `open`. A service from the released flag keeps today's open-to-every-tenant behaviour until the operator moves it to the file. A tenantless call to a `required` service is refused permanently. A failure to read the grant table is refused with a **transient** error that names the read failure. | 4 |
| 6 | Do grants cover the two recovery callers? | `ResolveCall` (a fixed `{}` to a separate lookup operation) is not checked. **`ReplayUnderOriginalKey` is checked**, because it re-dispatches the call with the tenant's secrets resolved; on a refusal it answers "cannot say" and the call stays ambiguous. | 4 |
| 7 | May a tenant see the list? | No tenant-facing API in v1. The operator sees declarations in the boot log and grants in `cleatctl`. | 4, 7 |
| 8 | How does an operation map to a request? | By default `POST {base}/call/{service}/{operation}` (unchanged), plus an optional per-service `path_template` containing exactly one `{operation}`. The issue's `POST {base}/GetCoverage` is `path_template: /{operation}`. **A `path_template` service must also carry an `operations:` allowlist** (Q25). No per-operation verb in v1. | 5, 6 |
| 9 | How is the operation name bounded in the path? | At call time, refuse with a permanent error a service or operation that is exactly `.` or `..`, in the two callers that send a guest-supplied operation. That refusal is the only bound; `url.PathEscape` is defence in depth only and changes no admitted name today. Dots inside a name stay allowed. | 5, 6 |
| 10 | Which statuses count as success? | 200, 201, 203 and 204 (an empty 204 body is returned as the JSON literal `null`, not `""`, so a typed call unmarshals it into a zero value instead of failing on an empty string). 202 and every other 2xx is a permanent error naming the status. The same set applies to the replay caller (201, 203, 204 resolve; 202 is "cannot say"). | 5 |
| 11 | What happens to a response over 1 MiB? | A permanent error naming the cap, as `cleat_fetch` already does, not silent truncation. Per-service `max_response_bytes`, default 1 MiB. The replay caller answers "cannot say" for an oversize body. | 5 |
| 12 | Per-service timeout or request size limit? | A per-service `timeout`, capped at the existing client timeout. No request-size limit beyond the guest's own. | 5 |
| 13 | Who sets the retry policy? | The workflow, through `DurableCallWithRetry`, as today. No operator override in v1. The idempotency key is unchanged. | 5 |
| 14 | Should redirects be followed? | No. All three callers refuse every 3xx. Only `forwardToService` classifies a 3xx as a **permanent** error naming the redirect; the two recovery callers keep their existing "cannot say" branch. | 6 |
| 15 | Plain http to a private address, and TLS? | Allowed, as is https. An optional per-service CA bundle (field `ca_file`, owned by S2). mTLS is out of v1. | 6, 8 |
| 16 | How does the worker authenticate to the service? | With an **operator-held** credential per service (fields `credential_header` and `credential_file` or `credential_env`, §6), from a worker-side source no tenant can read or write, in an operator-named header. A tenant-secret header is allowed only as an additional per-tenant credential, through a **new** per-service field naming the header and its `${secret:...}` value; the guest never names the header, and a reserved set of header names is refused at boot. | 6 |
| 17 | What does the service learn about the caller? | The worker sets `X-Cleat-Tenant`, `X-Cleat-Run-Id` and `X-Cleat-Workflow` from its context, overwriting any other value. The app may trust them only when the request carries the operator-held credential, or when it has bound the presented tenant credential to that same tenant. | 6 |
| 18 | Limit which tenant secrets may go to which service? | Yes, an optional per-service `secrets:` allowlist. When absent, today's behaviour holds. | 6 |
| 19 | Rate limiting per service or tenant? | Out of v1. | 6 |
| 20 | Metrics and logs? | Add a `service` attribute to the existing `cleat_calls_total` and a new per-service duration histogram and outcome counter, with a fixed outcome set; **no new operation label**, and the `operation` label that `cleat_call_retries_total` already carries today (fact 27) is removed in S5, which is a published-label change to announce. One Info log line without body or headers. | 7 |
| 21 | Circuit breaker in v1? | No. | 7 |
| 22 | What becomes of `--bench-svc-url`? | Unchanged and documented as benchmark-only. Grants do not cover it. | 3, 4 |
| 23 | Slicing order? | S1 the call-hardening fixes, S2 the services file, S3 headers and identity, S4 grants, S5 metrics, S6 (on demand) database declarations, S7 SDK documentation. S1 to S6 are serial on the worker's config and setup files; S7 follows S2 and S4. | 8 |
| 24 | May a declared name resolve into a private range? | State the READ fact (§6): today a declared host is exempt **by name**, from every exemptible range, whatever it resolves to. Recommend a per-service `private: true\|false` (default `false`, so loopback and RFC1918 are reachable only when the operator says so; the legacy flag keeps today's behaviour). | 6 |
| 25 | Bound the operations a `path_template` service can reach? | Yes: an `operations:` allowlist, **mandatory** when `path_template` is set and optional otherwise; an operation outside it is refused before dialling. | 5, 6 |

**Which code tasks this document feeds.** The slices in §8 change the worker's flags and its service caller (`cmd/cleat-worker/config.go`, `setup.go` and `service_egress.go`) and, for S4 and S6, a migration in each dialect. **None of them starts before this document has merged and a maintainer has answered the table above.** The document changes no behaviour and adds one file.

**The labelling rule of this document.** Every claim is marked **READ** (a place: file and function, or the issue, or a document, at the commit above), **DERIVED** (worked out from READ rows, which it names; not run), **INFERRED** (reasoned from documentation or from how something is built; not run) or **UNMEASURED** (not settled; §9 gives the command or test). A claim that carries none of the four is not made. **Nothing here was run:** no container, database, build or benchmark was started to write it. Every test named below is *proposed*, never existing, unless a row says READ.

---

## 2. What happens today

The issue says "there is no endpoint table and no service registry". That sentence was in `docs/reference/error-codes.md` until PR #4577 (`a092a924`, 2026-11-29) removed it; the tree no longer carries it. The facts below are what exists at `702cd32f`.

| # | Fact | Label, where |
|---|---|---|
| 1 | **The registry is a boot-time flag map, not a database table.** `dbServiceCaller.serviceEndpoints` is a `map[string]string` built from `--service-endpoints`. Its field comment says a map rather than a database lookup is deliberate, calls it "the first half of a two-step", and names the second half: a tenant-scoped `service_endpoints` table, which "needs a cache, because this sits on the call path". No such table exists. | READ, `cmd/cleat-worker/setup.go` (field comment on `serviceEndpoints`). `git grep -n service_endpoints -- 'migrations/*'` prints nothing; the positive control `git grep -c tenant_egress -- 'migrations/*'` prints rows |
| 2 | `--service-endpoints name=url,...` exists. At boot it rejects a dot in the name, a scheme other than http or https, a missing host and a duplicate; each is fatal. | READ, `cmd/cleat-worker/config.go` (`serviceEndpointsFlag`), `service_endpoints.go` (`parseServiceEndpoints`) |
| 3 | The flag has been released: it arrived in `70c182dc` (#1844, 2026-09-18), and the tags found by `git tag --contains 70c182dc` include `cleat/v0.3.1`. | READ, `git log -S serviceEndpointsFlag -- cmd/cleat-worker/config.go` |
| 4 | Routing order in `(*dbServiceCaller).call`: resolve `${secret:...}` in the body; then `http.fetch`; then the registered endpoint; then `--bench-svc-url`; then a **permanent** "not configured" error that names `--service-endpoints`. | READ, `setup.go` `call` |
| 5 | Secret references are resolved in the **body only**, for **any** service name, against the context's tenant. A **tenantless context passes the body through unresolved**. A reference to a missing secret is a permanent error. | READ, `setup.go` `resolveSecrets`; `engine.ResolveSecretRefs` |
| 6 | The request is `POST {base}/call/{service}/{operation}` with `Content-Type: application/json`, a `traceparent`, and `Idempotency-Key` when a key is set. The guest sets no header. | READ, `setup.go` `forwardToService` |
| 7 | Each call builds its own `http.Client` with `Timeout: serviceCallTimeout`. There is deliberately no pool, because a per-tenant policy checked at dial time and a shared connection pool do not compose; the comment says the answer, when this is hot, is a pool per tenant. | READ, `forwardToService` comment; `serviceCallTimeout` field comment in `setup.go` |
| 8 | The response is read through `io.LimitReader(…, 1<<20)`, so a body over 1 MiB is **cut without an error**. Only `200` is success. Anything else goes to `serviceStatusError`: a structured error body (a JSON object with a non-empty `code`) is kept, and its stated `retryable` wins; otherwise `4xx` is permanent except 408 and 429, and **everything else, including every 2xx other than 200 and every 3xx, is transient.** | READ, `forwardToService`, `serviceStatusError`; `egress-policy.md` "A registered service on a private address" states the cut |
| 9 | **DERIVED from 8 and 14:** a service that did the work and answers `201` or `204` shows the workflow a *transient* error, and under `DurableCallWithRetry` the call is retried, which repeats the side effect unless the service honours `Idempotency-Key`. | DERIVED; UNMEASURED until a test returns 201 (§9) |
| 10 | None of the three callers sets `CheckRedirect`, so the net/http default applies: up to 10 redirects, with 307 and 308 re-sending the method and body. A `client.Do` error is wrapped by `forwardToService` as a transient error. | READ: no `CheckRedirect` in `forwardToService`, `ResolveCall` or `ReplayUnderOriginalKey`. The net/http defaults are INFERRED from the standard library documentation |
| 11 | `serviceEgressGuard` builds `operatorServiceEgressGuard`, whose exempt set is the host of the endpoint being dialled. `TenantOptional` is true, `--egress-allowlist` still applies, and the plugin private-host set is not consulted. | READ, `cmd/cleat-worker/service_egress.go` |
| 12 | Ranges no exemption reaches: `169.254.0.0/16` (includes instance metadata), `fe80::/10`, `0.0.0.0/8`, `::/128`, `224.0.0.0/4`, `ff00::/8`, `192.0.0.0/24`, `192.0.2.0/24`, `198.18.0.0/15`, `240.0.0.0/4`. The exemptible ones are loopback, RFC1918, `100.64.0.0/10` and `fc00::/7`. The range is tested before the host; IPv4-mapped IPv6 is unmapped first; the guard resolves, checks the address and dials the checked IP. | READ, `engine/egress_policy.go` `deniedRanges`; the dial path in `service_egress.go` comment |
| 13 | A redirect hop to a **different public host** goes through the same guard and is not exempt, but is public, so it is allowed when the operator allowlist is empty. A hop to a different private host is refused. `Idempotency-Key` and `traceparent` would travel with the request to the new host. | DERIVED from 10 to 12; the header carry-over is INFERRED; UNMEASURED (§9) |
| 14 | `DurableCall` is one attempt. `DurableCallWithRetry` takes a `RetryPolicy` **chosen by the workflow**, with a host-side retry budget. `--write-ahead-intent-ops`, `--ambiguity-lookup` and `--idempotency-key-ops` cover ambiguity after a crash. | READ, `cleat/runtime.go` (`DurableCall`, `DurableCallWithRetry`, `DurableCallWithOptions`), `engine/durablecalls.go`, help text in `config.go` |
| 15 | `ResolveCall` and `ReplayUnderOriginalKey` use the same guarded per-call client and **each has its own status switch**. `ResolveCall` POSTs a fixed `{}` to `e.LookupOperation` (from `--ambiguity-lookup`, not the guest's operation): `200` resolved, `404` not sent, anything else (including a transport error) cannot say. **`ReplayUnderOriginalKey` re-issues the operation itself**: its comment says "SAME URL, SAME REQUEST ... This re-issues service.operation itself, exactly the route forwardToService uses"; it runs `resolveSecrets` on the original body and POSTs the result under the original key; `200` replayed, `409` retry later, anything else cannot say. It reads the body through the same bare 1 MiB limit. Neither classifies anything transient or permanent. | READ, `setup.go` `ResolveCall`, `ReplayUnderOriginalKey` and the doc comments above each |
| 16 | **DERIVED from 10 and 15:** `ResolveCall` follows a redirect today, so a redirect to a host that answers `404` yields "not sent" from a host that was never sent the call, and the engine may then send the call again. | DERIVED; UNMEASURED (§9) |
| 17 | **PR #4577 set today's documented baseline**, and this document must not contradict it. It removed the "no endpoint table" sentence, rewrote E005 and the execution design to describe `--service-endpoints` ("a worker restart with a flag, not a rebuild"), and added "A registered service on a private address" to `egress-policy.md`, with five tests named. A later commit touched one of the three files (`git log a092a924..origin/develop -- <the three files>` prints `e3a2ff6a`); read them at your head before editing. | READ, `git show --stat a092a924`; `docs/operations/egress-policy.md` |
| 18 | Any tenant on the worker may call any registered service, and `egress-policy.md` says so. | READ, `docs/operations/egress-policy.md` |
| 19 | Tenant egress grants live in a **database table** (`tenant_egress_allow`) managed by `cleatctl`, not in a worker flag. | READ, `engine/tenant_egress_store.go` (`egressSelectPlain`), `cmd/cleatctl/egressallow.go` |
| 20 | **The egress store has a call-path cache and the cache is per process.** `defaultEgressCacheTTL` is 30 s; the `TTL` comment calls it "the window in which a REVOKED host is still reachable"; `Invalidate` acts "in the process that made it. Other workers still wait out their TTL -- this is a cache, not a coordination mechanism". A read error returns an error rather than an empty list, and `egressGuard` refuses with a message naming the read failure. | READ, `engine/tenant_egress_store.go`; `setup.go` `egressGuard` |
| 21 | **The tenant egress layer denies by default and the operator layer allows by default.** The `egressAllow` comment: nil denies every guest fetch, "an absent policy is not permission". The `operatorEgress` comment: "defaults open where the tenant layer defaults closed, because the floor sits underneath it". `egress-policy.md`: "An empty list permits nothing." | READ, field comments in `setup.go`; `egress-policy.md` "Tenant policy" |
| 22 | The SDK names for a named call. Go: `DurableCall`, `DurableCallWithRetry`, `DurableCallTyped`, `DurableCallWithHeartbeat`, `DurableCallWithOptions` (`cleat/runtime.go`, `docs/reference/sdk-api.md`). Python: `durable_call`, `durable_call_retry`, `durable_call_heartbeat` (`python-sdk/cleat_sdk/_wit/wit_world/imports/durable_call.py`). Rust: `cleat_call` and its `_with_retry`, `_heartbeat`, `_typed` forms (`crates/cleat-sdk/src/host_calls.rs`). The Java and C# names were not read. | READ for Go, Python, Rust; UNMEASURED for Java and C# (§9) |
| 23 | **DERIVED from 4 and 14: a worker that does not declare a service a run calls records a permanent failure in that run's history**, where a worker that does declare it would have succeeded. Two workers with different declarations therefore already give the same call different **stored** outcomes, depending on which worker claimed the run. | DERIVED |
| 24 | The only bound on service and operation names is `validServiceName`, `[a-zA-Z0-9._-]+`, non-empty, applied at the ABI. It refuses `/` and admits `.` and `..`. Every admitted character is unreserved in a URL path, so `url.PathEscape` leaves every admitted name unchanged, `..` included. | READ, `engine/memory.go` `validServiceName`. The escape claim is DERIVED from the RFC 3986 unreserved set |
| 25 | Dotted operation names are supported today: `--ambiguity-lookup` and `--idempotency-key-ops` keys are `service.operation`, split on the first dot, so an operation may contain dots. | READ, `cmd/cleat-worker/ambiguity_lookup.go`, `idempotency_key_ops.go` |
| 26 | `forwardToService` and `ReplayUnderOriginalKey` interpolate the guest's service and operation into the URL with `fmt.Sprintf` and no escaping, so an operation of `..` makes a path one level up, on the operator's own declared host. `ResolveCall` interpolates the configured lookup operation, not the guest's. How a server resolves that path is not known. | READ, the three `Sprintf` lines; the server side is INFERRED; UNMEASURED (§9) |
| 27 | A per-call span exists: `telemetry.EventSpan(callCtx, step, "call", service, operation)`. `forwardToService` writes one `slog.Debug("BENCH-SVC-CALL", ...)`. **Metrics already exist, built with OTel (`meter.Int64Counter`, `Float64Histogram`) in `monitoring/prometheus/metrics.go`:** `cleat_calls_total` (`RecordCall`, label `workflow_name` only, one increment per fresh `DurableCall`), `cleat_ambiguous_calls_total` (label `outcome`), `cleat_plugin_call_duration_seconds` (labels `plugin`, `func`) and **`cleat_call_retries_total`, which carries `service` AND the guest-chosen `operation` today**: `freshCallWithRetry` calls `RecordCallRetry(ctx, attribute.String("service", service), attribute.String("operation", operation))`. Production wiring exists (`cmd/cleat-worker/main.go` creates the metrics instance; `setup.go` assigns `eng.Metrics = w.Metrics`). **There is no per-service call counter, outcome counter or duration histogram**, and the `operation` series on the retry counter is unbounded by the guest. | READ, `engine/durablecalls.go` (`RecordCall`, `RecordCallRetry` call sites), `monitoring/prometheus/metrics.go`, `main.go`, `setup.go`. Known-positive command in §9 |
| 28 | `cleat_fetch` already fails an oversized response with an error that names `--workflow-fetch-max-response-bytes` (default 1 MiB) "rather than being cut". The `DurableCall("http","fetch")` path truncates. | READ, `egress-policy.md`; the `httpFetchMaxBody` comment in `setup.go` |
| 29 | The worker has **no config file**: only flags. | READ: `grep -nE '"config"' cmd/cleat-worker/config.go` prints nothing; the positive control `grep -n '"service-endpoints"'` on the same file prints a row |
| 30 | `docs/reference/worker-config.md` does not mention `service-endpoints`. | READ, `grep -n 'service-endpoints' docs/reference/worker-config.md` printed nothing at `702cd32f` (the file exists) |
| 31 | `docs/index.md` lists no design document, and the change-feed design's PR added none. | READ, `grep -n 'design/' docs/index.md` printed nothing |

**Headline.** The flag registry and its egress guard exist (facts 1, 2, 4, 6, 11, 12) and #4577 documented them (17). What is missing is a database registry, per-tenant control, a header channel, and a hardened call (§3).

---

## 3. What is missing, and therefore the scope (decision 1)

**Gaps, each tied to a fact above:**

- no per-tenant control: any tenant calls any registered service (1, 18);
- a fixed path `/call/{service}/{operation}`, which the app must implement as a cleat-specific route (6);
- no header channel to the service, so the worker cannot authenticate to it, and no caller identity (5, 6);
- declarations can differ across workers, with stored consequences (23);
- redirects are followed, and retried as transient (10, 13, 16);
- only 200 succeeds, a non-200 2xx is transient, truncation is silent (8, 9);
- `.` and `..` are admitted in the path (24, 26);
- no per-service call counter, outcome counter or duration histogram, an unbounded guest-chosen `operation` label on the retry counter, and no per-service timeout (7, 27);
- a connection handshake on every call (7): **out of v1**, recorded as a measurement in §9; the per-tenant pool comment in `forwardToService` is the stated answer, and no slice builds it;
- the `--bench-svc-url` fall-through sits beside the registry (4);
- a body secret can go to any declared service (5).

**What is not missing, so nobody rebuilds it:** the flag registry, the egress floor and its rebinding check, the idempotency key, retry, the ambiguity flags, and the per-call span. Five tests already cover the exemption, confirmed with `git grep -n 'func <name>'`:

- `TestAGuestCannotReachAHostTheOperatorDidNotRegister`, `TestARegisteredEndpointOnLoopbackIsReachable` and `TestARegisteredEndpointIsStillSubjectToTheEgressFloor`, in `cmd/cleat-worker/a_named_service_reaches_a_registered_endpoint_test.go`;
- `TestAServiceEndpointIsExemptOnlyForTheHostItRegistered` and `TestARegisteredEndpointStillCannotReachInstanceMetadata`, in `cmd/cleat-worker/service_egress_test.go`.

No slice below proposes a test that duplicates these.

**Scope decision.** Options: (a) design everything the issue lists as if nothing existed; (b) design only the gaps above. **Recommend (b)**: (a) would redesign a released flag and contradict #4577. The issue's central safety property, that the workflow never supplies an address, **already holds** (fact 4).

---

## 4. Configuration shape, grants, the grant default, and the grant cache (decision 2)

### Where the declaration lives

- (a) **Extend the flag syntax** (`name=url;timeout=5s;...`). No new file, but a flag value cannot carry a header credential reference cleanly and every new field changes a released flag's grammar. Rollback: revert the parser.
- (b) **`--services-file`** (a JSON or YAML file naming each service with its address and fields). **The file carries the address**, so a service can be moved to it from the flag. The flag stays as the legacy form. At boot both are merged into **one** per-service map that all three callers already read (each reads it at `call`, `ResolveCall` and `ReplayUnderOriginalKey`). Today that map is `map[string]string` (`setup.go`), which cannot carry `path_template`, `timeout`, `operations`, grants or credentials, so **the value type becomes a record** (address plus those fields), and the legacy flag fills a record with defaults. A name present in both is refused at boot, like a duplicate today (fact 2). **The loader reuses `parseServiceEndpoints`'s rules for every entry** (no dot in the name, http or https, a host, no duplicate), because a file entry named `billing.charge` would otherwise be silently unreachable, the failure fact 2's rule exists to prevent. A file entry with no address is refused. **The merge happens before the callers are built**, so `--ambiguity-lookup` and `--idempotency-key-ops` entries for a service declared only in the file resolve against the merged map: `ResolveCall` and `ReplayUnderOriginalKey` answer "cannot say" with an error when the map lacks the service. Cost: one flag, a parser, a boot validation, `worker-config.md`. Rollback: unset the flag.
- (c) **A database table plus `cleatctl`.** Per tenant, changeable without a restart, but it needs a call-path cache (fact 1). Cost: a migration in each of three dialects, a store, a cache, a skip-ledger fragment for per-dialect tests.
- (d) **A services block in a worker config file.** The worker has none (fact 29), so this introduces the first one: its format, its precedence over every existing flag, its documentation, and a decision about every other flag. A larger change than this design needs.

**Recommend (b) for v1 and (c) on demand.** No migration number is proposed anywhere in this document; a slice that needs one says "a new migration in each dialect".

### Must workers agree?

**Yes, the change-feed reasoning applies**, and it is argued from fact 23 rather than assumed: a per-worker declaration already lets two workers record different outcomes for one call. v1 still keeps declarations per worker, because an address is deployment-local, like a connection string, and the operator controls every worker's configuration. The mitigation is a hash of the resolved set (grant mode included) logged at boot, and a documented rule. **What remains, stated plainly:** until S6, a run's outcome can depend on which worker claimed it if declarations differ.

### Where a grant lives

- (a) A per-service `tenants:` list in the file. The file is per worker, so a refused grant, which is a permanent error recorded in history (fact 23's mechanism), would depend on the claiming worker.
- (b) A database table managed by `cleatctl`, mirroring `tenant_egress_allow` (fact 19). Cost: a migration in each dialect, a store, a `cleatctl` command, tests per dialect with skip-ledger fragments.

**Recommend (b).**

### The grant default (a decision of its own)

The issue asks for services "granted to tenants as egress is today". Egress is default-deny per tenant (fact 21). Today's services are default-open (fact 18) and that has been released since `cleat/v0.3.1` (fact 3).

- (i) **Default-open, with a database row that marks a service restricted.** Compatible with every release, but a service newly added is callable by every tenant at once: the opposite of egress, and of the issue's wording.
- (ii) **Default-deny for every service, as egress is.** Matches the issue, but breaks every released `--service-endpoints` deployment on upgrade until each tenant is granted. Cost: a release note, an upgrade step, a documented break; rollback is a downgrade.
- (iii) **Default-deny for a service declared in `--services-file`, and default-open for one from the released flag.** Every file entry carries a **mandatory** `grants: required|open` field (not optional: a deployment whose calls carry no tenant can grant nothing, and `open` is its only way to use the file at all). Every new declaration matches egress by saying `required`, and no released deployment changes. Cost: two behaviours to document; and the mode is per worker (it sits with the declaration), so it goes into the boot hash and shares fact 23's hazard.

**Recommend (iii).** The legacy flag's default-open is a compatibility exception, documented in `egress-policy.md` as today (facts 17, 18); an operator closes it by moving the entry to the file. Flipping the flag's default is a later, separately announced decision, not part of these slices. Under (iii) the restriction row of (i) is not needed: deleting the last grant of a `required` service leaves it closed. A **tenantless call** to a `required` service is refused permanently (fail closed, as `egressGuard` does with no tenant). A **failure to read the grant table** is refused with a **transient** error naming the read failure: an outage is not a grant decision, and a retry after it succeeds.

### The grant lookup and its cache (a decision of its own)

The check sits on the call path. The model it copies caches for 30 s, and invalidation acts in one process only (fact 20).

- (a) **A query on every call, no cache.** Always fresh. One indexed query per declared call, small beside the HTTP round trip the call makes anyway (INFERRED; §9 gives the benchmark).
- (b) **A TTL cache exactly as `TenantEgressStore` does.** Cheap, but for up to one TTL after a grant, revoke or default change workers disagree, and **a worker with a stale "not granted" records a permanent failure in history while another succeeds**: fact 23's hazard inside the window.
- (c) **A cache with cross-worker invalidation.** Fresh within the propagation delay, but no such mechanism exists (fact 20: "not a coordination mechanism"). It would need a notification channel on PostgreSQL and a polled version counter on the other two dialects: three dialect paths and a new skip-ledger surface.
- (d) **A TTL cache in which only an "allowed" answer is served from the cache.** A cached or absent "not granted" is re-read from the database before the call is refused. Cost: (b) plus **one database query per refusal**: a workflow looping on an ungranted service costs one query per call. That is proportionate, because each such call also writes a history event, and it is the price of never serving a refusal from the cache.

**Recommend (d).** It removes exactly the stored-outcome hazard: a permanent refusal is always decided against the database at that moment. A new grant takes effect on the next call on every worker. A revoke takes up to one TTL, the window `egress-policy.md` already documents for a revoked egress host. **The document promises only this.** It does not claim that workers never disagree: during a revoke a call may still succeed on a worker for up to one TTL.

### Which paths the grant check covers

The check belongs **inside the declared-endpoint branch of `call`**, where the service name is looked up in the declaration map. A name routed by `--bench-svc-url` reaches `forwardToService` through the fall-through (fact 4), not through that branch, so grants do not cover it; this is a reason it stays benchmark-only (Q22).

- `ResolveCall`: **not checked.** It sends a fixed `{}` to a separate operator-configured lookup operation (fact 15), so it asks about a call already sent under a grant, and refusing it would leave that call ambiguous rather than settle it.
- `ReplayUnderOriginalKey`: **checked.** It is a full re-dispatch with the tenant's secrets resolved into the body (fact 15), and it performs the operation if the service never received the first attempt, which is exactly when the first outcome was ambiguous. After a revoke an unchecked replay would send a call the grant no longer permits. On a refusal it returns `IdempotencyReplayCannotSay`, the protocol's existing safe answer; **the cost is that the call stays `[AMBIGUOUS]`** until the operator re-grants or resolves it. The alternative, leaving it unchecked, is stated plainly: a replay can re-send an ungranted call, with its secrets. **Recommend checking.**

### Proposed tests (each with its mutant or known-positive)

1. **Separating the default options.** An ungranted tenant calls a service freshly declared in the file with `grants: required` and is refused with a permanent "not granted". The known-positive is the same call to the same service declared through `--service-endpoints`, which **succeeds** (that is option (i)'s behaviour, which the recommendation rejects for new declarations). Mutant 1: default the file to `open`; the first case goes red. Mutant 2: deny legacy entries by default (option (ii)); the known-positive goes red.
2. A tenantless context against a `required` service is refused. Mutant: pass the tenantless context through, as `resolveSecrets` does.
3. **The stale window.** Two store instances on one database with a frozen clock. Worker B checks tenant T (granted nothing) and is refused; worker A inserts the grant; B checks again within the TTL and must **allow**, because a refusal is re-read, not served from the cache. Mutant: serve the cached grant set's refusal without a fresh read (option (b) above); B refuses. Separately, a revoke case: B caches "allowed", A revokes, B still allows within the TTL (the documented window, asserted so it cannot silently grow) and refuses after it.
4. A grant-table read error gives a **transient** error naming the read. Mutant: return an empty grant set on error; the call is permanently refused.
5. **Revoke between the first attempt and the replay.** A recorded ambiguous call, the grant revoked, then the replay: it returns `IdempotencyReplayCannotSay` and **no request arrives at the service** (a server counting requests is the known-positive: with the check removed, the count is 1). Mutant: skip the check in the replay caller.

---

## 5. The call (decision 3)

**Path.** The default stays `POST {base}/call/{service}/{operation}` (fact 6). Options: (a) keep it only; (b) add a per-service `path_template` with one `{operation}` placeholder, checked at boot for exactly one placeholder and an http(s) base; (c) a verb per operation. **Recommend (b).** The issue's example route, `POST http://api.internal:8000/GetCoverage`, is `path_template: /{operation}` on that service. A change to the path **covers all three callers** (fact 15). Rollback: remove the field; the default is unchanged.

**What `path_template` widens, and the bound (Q25).** Under the fixed route a guest reaches only paths under the app's dedicated `/call/{service}/` prefix. Under `/{operation}` the guest chooses any single-segment top-level POST route on the operator's app (charset `[a-zA-Z0-9._-]+` minus `.` and `..`, fact 24), including an admin or internal route, now with the operator credential and the identity headers of Q16 and Q17 attached (DERIVED from facts 6 and 24 and §6). Options: (i) accept it and document it; (ii) a per-service `operations:` allowlist, the mirror of Q18's `secrets:`; (iii) forbid a template that has no fixed prefix. **Recommend (ii), mandatory whenever `path_template` is set**: the operator lists the operations, an operation outside the list is refused permanently before dialling, and a service on the default route may leave it unset. Proposed test: a template service with `operations: [GetCoverage]` refuses `admin` with no request reaching a counting server (known-positive: `GetCoverage` arrives). Mutant: ignore the list.

**The operation name is bounded at call time** (Q9). Options: (a) refuse exactly `.` and `..`, for the service name too; (b) refuse every dot; (c) escape only. **Recommend (a)**, in the two callers that send the guest's operation (fact 26; `ResolveCall` sends the configured lookup operation and is not reached by a guest-supplied name). (b) is rejected because dotted names are supported today (fact 25). (c) is rejected as a bound because under fact 24's charset `url.PathEscape` changes no admitted name, `..` included; it is listed as defence in depth for the day the charset widens, and the document says it changes nothing today. Proposed test: an operation of `..` against an httptest server that records the raw request path; today the server sees a path with the extra level (red), the proposal refuses before dialling (green). Mutant: remove the refusal and keep the escape; the test goes red, which shows the escape is not the bound.

**Encoding** stays JSON in and out.

**Success set** (Q10). Options: (a) 200 only, as today; (b) every 2xx; (c) 200, 201, 203, 204. **Recommend (c)**: a durable call needs a final result, and 202 means "accepted", not a result, so 202 and any other 2xx are permanent errors naming the status. This repairs fact 9. **Both callers that send the operation must agree**: `ReplayUnderOriginalKey` today counts only 200 as resolved (fact 15), so a service that answered the original with 201 answers the replay with 201 and the call can never settle by replay. In the replay, 201, 203 and 204 become `IdempotencyReplayResolved`, and 202 becomes `IdempotencyReplayCannotSay`, without changing its protocol. S1 changes the existing `TestReplayUnderOriginalKey_StatusCodeDecidesTheOutcome` (`cmd/cleat-worker/an_idempotency_key_replay_is_settled_by_status_code_test.go`), which pins today's replay statuses. Proposed tests: a server returns 201 and counts requests, under `DurableCallWithRetry`: today the count exceeds 1, under the proposal it is 1; a server returns 202 and the call gets a permanent error naming 202; a replay against a server returning 201 resolves.

**Response size** (Q11). Options: (a) keep the silent cut; (b) a permanent error naming the cap, as `cleat_fetch` does (fact 28). **Recommend (b)**, with a per-service `max_response_bytes` defaulting to 1 MiB. In the replay caller an oversize body is "cannot say", not a truncated `Resolved` (today the replay returns the cut body as resolved and the engine records it, so the outcome a run records would otherwise depend on whether it passed through replay). Proposed test: a server returns `1<<20 + 1` bytes; mutant: restore the bare `LimitReader`.

**Timeout and request size** (Q12). A per-service `timeout`, capped at the existing client timeout (fact 7). No request-size limit beyond the guest's own. Proposed test: a server that sleeps past a 100 ms `timeout` gives a transient timeout error; a `timeout` above the cap is refused at boot. Mutant: ignore the field (the call waits for the global timeout).

**Retry** (Q13). The workflow chooses it (fact 14). Options: the workflow only (recommended), or an operator-side ceiling per service. The host already carries a retry budget; a second ceiling is a second thing to keep in step, so it is out of v1. `Idempotency-Key` stays replay-stable.

**Error codes.** E005's wording and `serviceStatusError` need an entry for each new permanent error (a refused name, a refused status, an oversize body, a redirect, not granted). They are text changes in S1 and S4.

**Scope of each change.** A change to the path, the headers or the success set covers all three callers; a change to the **transient or permanent classification** is made only in `forwardToService`, because the two recovery callers have their own protocols and classify nothing (fact 15). The success set and the size cap are not classification: they decide what a response *means*, so both callers that send the operation follow them.

---

## 6. Security (decision 4)

**The private exemption is only for the declared host, and the `fetch` floor does not change.** The guards that keep it so exist (READ): `TestOnlyThePluginTransportCarriesThePrivateHostExemption` (`cmd/cleat-worker/only_the_plugin_transport_is_exempt_test.go`) and `plugins/every_plugin_routes_its_egress_through_the_guard_test.go`, which matches the selector name of the dial-context function against an exact allowlist (`egressGuard` or `serviceEgressGuard`). No slice adds a new setter of `PluginHostExempt`; the existing ones are `service_egress.go` and `plugin_egress.go` (plugin endpoints, which hold the exemption legitimately). DNS is resolved at dial and the checked IP is dialled; the non-exemptible ranges are those in fact 12.

**What the exemption does and does not check (READ, `engine/egress_policy.go`, the range loop).** The exemption is decided **by host name**: `g.PluginHostExempt(host)` is called with the name, and for any exemptible range it returns allowed whatever address the name resolved to. So the check after resolution polices only the non-exemptible ranges (fact 12). A declared name that is meant to resolve to a public address can be pointed, by whoever answers its DNS, at RFC1918 space or at `127.0.0.0/8`, which includes the worker's own API and admin surface, and the call is allowed. Options: (a) today's behaviour, kept; (b) a per-service `private: true|false` field checked at dial, so a declared host may reach exemptible ranges only when the operator says so; (c) refuse loopback for declared services unless the service is named explicitly as loopback. **Recommend (b)**, default `false` for file entries (the legacy flag keeps (a), as with grants: a compatibility exception, documented). Proposed test (Q24): a declared name resolving to `127.0.0.1` under a stub resolver is refused with `private: false` and reached with `private: true` (known-positive). Mutant: exempt by name only, as today; the refusal case goes red. Slice: S2 (field) with the dial check in `service_egress.go`.

### Redirects (Q14)

Options: (a) keep following; (b) refuse every 3xx in all three callers (`CheckRedirect` returning `http.ErrUseLastResponse`); (c) follow only to the declared host. **Recommend (b)**: a redirect target is chosen by the service, not by the operator, and (c) needs a second allowlist for no demonstrated need. **Only `forwardToService`** maps a 3xx response to a **permanent** error naming the redirect, because a transient one is retried (fact 8). `ResolveCall` and `ReplayUnderOriginalKey` get the refusal only: a 3xx then reaches their existing "cannot say" default, which is the right answer (fact 16), and adding a permanent-error return there would change the ambiguity protocol.

Proposed tests: (i) for `forwardToService`, table-driven over 301, 302, 303, 307 and 308: server A redirects to server B, a second httptest listener under a non-exempt name; expect a **permanent** error naming the redirect and **no request** at B, so neither `Idempotency-Key` nor `traceparent` leaves. Mutant 1: remove `CheckRedirect` (B receives a request). Mutant 2: keep it but drop the 3xx classification (the error is transient). (ii) for the recovery callers: A redirects to B, and B answers `404` (for `ResolveCall`) or `200` (for `ReplayUnderOriginalKey`); expect "cannot say" and no request at B. Mutant: remove `CheckRedirect`; `ResolveCall` returns "not sent".

### TLS (Q15)

Options: (a) https only for private addresses; (b) http and https both, as today, plus an optional per-service CA bundle; (c) mutual TLS. **Recommend (b)**: a cluster-internal service on a private network commonly speaks plain http (INFERRED from how such services are usually deployed; fact 2 already allows it), and (a) would break that. mTLS is out of v1. The CA bundle is a new mechanism owned by S2 (`ca_file`). Proposed test: an httptest TLS server with a private CA is reachable with `ca_file` set and refused without it (known-positive: the same server with the CA). Mutant: ignore `ca_file`.

### Credentials and caller identity (Q16, Q17)

Options: (a) a tenant-secret header only; (b) an **operator-held** credential per service, read from a worker-side file or environment reference, which tenants never see; (c) a signed request over tenant, run and body with an operator key (out of v1).

The argument: under (a) a tenant knows its own credential (DERIVED: tenants write their own secrets; READ `docs/how-to/use-secrets.md`). If a tenant can reach the app by another route, it can send its valid credential with `X-Cleat-Tenant: B`, and an app that trusts the headers on (a) alone then acts for B. Under (b) the tenant does not hold the credential. **Recommend (b)** as the basis for trusting identity headers, and (a) only where the app binds each credential to one tenant.

**The mechanism costs something and is new.** Secret resolution today is **body-only** (fact 5); nothing puts a resolved tenant secret into a header. **Operator credential fields (option (b), the recommendation):** `credential_header` (the header name, operator-named) and exactly one of `credential_file` or `credential_env` (the worker-side source, read at boot and on no tenant path, never logged, and left out of the boot hash except as a presence flag). **Optional per-tenant credential (option (a)):** an operator-configured per-service field naming the header (for example `tenant_auth_header: X-Api-Key`) whose value is a `${secret:...}` reference resolved per tenant in S3. The guest cannot choose the header name (it chooses only service, operation and body: fact 6), and the file loader refuses at boot a reserved set of names (`Idempotency-Key`, `traceparent`, `Content-Length`, `Content-Type`, `Host`, and the three identity headers), because the request builder sets those itself. Cost: S3's files plus `docs/reference/worker-config.md`, which documents the `--services-file` schema and these fields.

The worker **overwrites** `X-Cleat-Tenant`, `X-Cleat-Run-Id` and `X-Cleat-Workflow` from its context. Go strips `Authorization` across hosts on redirect (INFERRED), which does not cover a custom header; redirects are refused (Q14), so no header leaves the declared host.

Proposed tests: (i) worker side: the identity headers equal the context's tenant and run, and the operator credential is present; mutant: take the tenant from the body. (ii) **the forged-header known-positive**, written as a documented example in the guide rather than a repository test, since no reference app exists in the tree: a request carrying tenant A's credential and `X-Cleat-Tenant: B` is **accepted** by an app that trusts the headers on scheme (a) alone, which shows the case the scheme does not prevent; under (b) it lacks the operator credential and is refused. (iii) secrets are resolved after the recorder, so the recorded event holds `${secret:x}`, not the value; known-positive: resolve before recording. That ordering is asserted today by `engine/secret_resolution_stays_past_the_recorder_test.go` (UNMEASURED whether it asserts the recorded value; read it before relying on it, §9).

### What a compromised workflow definition can do, and what bounds it

It can call any declared service it is granted, with any operation and body; send any of its tenant's secrets in a body (fact 5); choose operation names, bounded only by fact 24's charset and Q9's refusal of `.` and `..` (and by Q25's allowlist on a template service); and, **today**, generate unbounded `operation` series on `cleat_call_retries_total` (fact 27). The new metrics add no such label (Q20), and S5 removes the existing one. **The bounds** are the operator's list, the grants with the default-deny of Q5, the `private` field (Q24), the `operations:` allowlist (Q25), the optional `secrets:` allowlist (Q18), the timeout and the response size. Rate limiting is out of v1 (Q19): the cost of omitting it is that a granted tenant can call a granted service as fast as the worker will run it.

Proposed test for Q18: with `secrets: [token_a]`, a body referencing `${secret:token_b}` is refused permanently and nothing is sent. Mutant: ignore the allowlist.

---

## 7. Observability and operations (decision 5)

- **Metrics (fact 27: some exist).** Options: (a) add a `service` attribute to `cleat_calls_total` and give it an `outcome` attribute; (b) a new series (`cleat_service_calls_total`, `cleat_service_call_duration_seconds`). **Recommend (b) for outcome and duration, and (a) is rejected**: `cleat_calls_total` is incremented in `freshCall` before any routing (READ, `engine/durablecalls.go`), so it counts every fresh call whatever serves it, and a dashboard panel already groups it by `workflow_name` (cleat#1444), so a new label changes a published series. The new series carry `service` and a fixed outcome set only: `ok`, `client_error`, `server_error`, `timeout`, `refused`, `not_granted`, `redirect`, `oversize`. **No operation label**, because the guest chooses the operation. The existing `operation` label on `cleat_call_retries_total` is **removed in S5** (a published-label change, announced in the changelog fragment); the alternative, a cap, is rejected because a cap is a second mechanism to keep honest. The boot hash (Q3) is logged at boot by S2 (declarations) and S4 (grant mode).
- **Log.** One Info line per call (service, outcome, duration, status), without body or headers. Today there is only a Debug line (fact 27).
- **Audit record.** The existing per-call span (fact 27) and the recorded event; the grants are in the database and visible through `cleatctl`.
- **Error codes.** E005 gains the entries named in §5.
- **How an operator sees the declared list.** The boot log, with the hash and each service's grant mode. A tenant sees nothing in v1 (Q7).
- **Circuit breaker.** Out of v1 (Q21): the workflow's retry policy already bounds attempts per call, and a breaker needs shared state across workers.
- Proposed test: a cardinality test calls with 1000 distinct operation names and asserts at most one series per service and outcome. Mutant: add an `operation` label.

---

## 8. Slicing into pull requests

Smallest first. Every slice is one reviewed pull request; the code tasks start only after the table in §1 is answered. **Serial conflicts:** every slice touches `cmd/cleat-worker/setup.go`, and S2, S3 and S4 touch `config.go`; both files are also touched by the per-tenant retention setting (cleat#3707, open when this was written) and the Python build's `--api-key-file` work (cleat#4549, open), so each slice rebases on whichever of those lands first. `gh pr list --repo cleat-team/cleat --state open` returned an empty list at the time of writing (MEASURED 2026-12-03; its positive control, `--state merged --limit 3`, printed rows); **re-check at each PR's open time.**

| slice | files | guards it trips | depends | revert |
|---|---|---|---|---|
| S1: redirects refused in all three callers; 3xx permanent in `forwardToService` only; success set; oversize error; `.`/`..` refused; the replay caller follows the same status and size rules | `cmd/cleat-worker/setup.go`, a new test file in `cmd/cleat-worker/`, an edit to `an_idempotency_key_replay_is_settled_by_status_code_test.go`, `changelog.d/4515-*.md`, `docs/reference/error-codes.md`, `docs/operations/egress-policy.md` (the "cut without an error" line) | the `cmd/cleat-worker` test package; `check-changelog-fragments.py`; `check-test-only-code.sh`; `check-plan-references.py` | none | revert the PR |
| S2: `--services-file` (address, `grants`, path template, `operations`, `private`, `ca_file`, timeout, `max_response_bytes`), merged with the flag map before the callers are built; the boot hash of the resolved set (declarations; S4 adds grant mode) | `config.go`, `service_endpoints.go`, `service_egress.go`, `setup.go`, `docs/reference/worker-config.md` | `TestEveryDocumentedFlagDefaultMatchesTheCode` in `cmd/cleat-worker/a_documented_default_matches_the_code_test.go` (READ): it compares the **documented rows** with the code, so it reports a wrong documented default and **never an undocumented flag**; the `--services-file` row is therefore written by hand and the guard covers it only once written; changelog | S1 (same function) | revert; unset the flag |
| S3: operator credential (`credential_header`, `credential_file`/`credential_env`), tenant-secret header, identity headers, `secrets:` | `setup.go`, `service_endpoints.go`, `docs/reference/worker-config.md`, `docs/how-to/use-secrets.md`, `docs/operations/egress-policy.md` | changelog | S2 (reads its schema) | revert |
| S4: grants, the grant default and the grant cache, in the database plus `cleatctl`; adds grant mode to the boot hash | a new migration in each dialect (unnumbered here), an `engine/` store with the cache of §4 (d), `cmd/cleatctl/`, `setup.go`, `egress-policy.md` | the migration guards (including `check-postgres-migration-citations.py`); the skip ledger `scripts/skip-ledger.d/` for per-dialect tests; `go test -p 1` for database-backed packages | S2 (`grants:` is a file field) | the migration is additive; the store can be left unused |
| S5: metrics and log; removes the `operation` label from `cleat_call_retries_total` | `setup.go`, `engine/durablecalls.go`, `monitoring/prometheus/metrics.go` | `monitoring/prometheus/counter_help_matches_total_sample_test.go`, `monitoring/prometheus/dashboard_metrics_test.go` and `dashboard_queries_match_metric_labels_test.go` (READ: the last one names the retry counter's `service` and `operation` attributes); changelog | S1 | revert |
| S6 (on demand): declarations in the database, a hash column on the worker row | migrations, `engine/`, `cmd/cleatctl/` | as S4 | S4 | additive migration; leave unused |
| S7: SDK documentation | `docs/reference/sdk-api.md` (the `DurableCall` section: a declared service is called through the same API, with pointers to `worker-config.md` and `egress-policy.md`); the four SDK READMEs, each only where it already describes a named call | `check-doc-consistency.sh` (it also runs `check-host-call-counts.py`; this document and S7 state no host-call count); `check-plan-references.py`; `no-changelog:` (docs only) | S2 and S4 (it documents the schema and the default) | revert |

- No slice touches `ABI.md` or the host ABI: the guest call is unchanged, and the SDKs need no code change (fact 22). S7 is documentation only.
- `python-sdk/README.md` was last rewritten by #4577 and cleat#4519 (both merged; READ, `git log -3 -- python-sdk/README.md`); re-check for open pull requests touching the READMEs at S7's open time.
- The tree guards in §6 stay green, and no slice adds a new setter of `PluginHostExempt` (the existing ones are `service_egress.go` and `plugin_egress.go`).

---

## 9. Not measured, and what would measure it

| item | what would measure it |
|---|---|
| fact 9: a `201` is retried | the §5 test: a server returns 201 and counts requests under `DurableCallWithRetry` |
| fact 10: the net/http redirect defaults | the §6 redirect test, table-driven over 301, 302, 303, 307, 308 |
| fact 13: a public redirect hop is allowed, and the headers travel with it | the same test with server B on a public-looking test name; assert B's request headers |
| fact 16: `ResolveCall` answers "not sent" from a redirected host | the §6 recovery-caller test (B answers 404) |
| fact 26: how a server resolves `..` | the §5 test: an httptest server recording `r.RequestURI` |
| `Authorization` stripping across hosts | covered by the redirect test once S3 adds headers |
| a 1 MiB cut producing invalid JSON downstream | a service returning a valid JSON body of `1<<20 + 1` bytes; read the recorded result |
| the grant cache window | §4 test 3, two store instances with a frozen clock |
| the cost of one grant query per call (option (a)) | a benchmark of the grant read against a local `httptest` round trip, not run |
| the per-call handshake cost (fact 7) | a benchmark of `forwardToService` against a local server with and without a reused connection, not run |
| fact 22: Java and C# names | `git ls-files crates/cleat-java packages/cleat-csharp \| xargs grep -ln 'cleat_call'`, run in bash |
| fact 27: which metrics exist | `git grep -n 'cleat_calls_total\|cleat_call_retries_total\|cleat_plugin_call_duration_seconds' -- monitoring/prometheus/metrics.go` (known-positive: prints the registrations); `git grep -n 'RecordCallRetry' -- engine/durablecalls.go` (prints the `service` and `operation` attributes). A metric that carries a `service` label is found by `git grep -n 'attribute.String("service"' -- engine`; "no per-service counter or histogram" is the **absence** of a `cleat_service_*` registration (`git grep -n 'cleat_service_' -- monitoring/prometheus/metrics.go` prints nothing and exits 1), with the registrations above as the known-positive |
| §6 test (iii): the recorder ordering test | read `engine/secret_resolution_stays_past_the_recorder_test.go` and state what it asserts |
| the guard for a documented flag, and the metrics file (§8) | `git grep -ln 'worker-config.md' -- cmd/cleat-worker` (known-positive: the output includes `a_documented_default_matches_the_code_test.go`, among incidental mentions); `git grep -ln 'Int64Counter\|Float64Histogram' -- monitoring` (known-positive: prints `metrics.go`) |
| the dial-time exemption by name | the §6 stub-resolver test (Q24) |
| open pull requests touching the files in §8 | `gh pr list --repo cleat-team/cleat --state open --limit 300 --json number,title,files`, at each slice's open time |
| guards **not run** for this document | `scripts/ci-check.sh` and the pinned lint build the Go tree, and this task starts no build; the change adds one markdown file and cannot alter a Go, Rust or Python result |

**Cut for time, and marked here.** The SDK names for Java and C# were not read (fact 22); the guard names for S7 were not all read (§8). Each is a row above.
