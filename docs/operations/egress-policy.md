# Controlling what workflows and plugins can reach

A cleat workflow can ask the worker to fetch a URL. So can several plugins.
Both are outbound HTTP made *by your worker, from your network position* — so
the question "what may it reach" is a security one, and cleat answers it with
two policies that must both agree.

> **A destination is reachable only when the operator permits it *and* the
> requesting tenant permits it.** Either one saying no is a refusal, and the
> refusal says which.

## The three layers

| layer | set by | default | can it be widened? |
|---|---|---|---|
| **floor** — loopback, link-local, RFC1918 and friends | nobody | always refused | **no** |
| **operator** — `--egress-allowlist` | you | empty permits every *public* host | by you |
| **tenant** — `cleatctl egress-allow` | per tenant | empty permits **nothing** | only narrower |

The operator layer defaults **open** and the tenant layer defaults **closed**.
That is not an inconsistency. The floor sits underneath both, so "every public
host" really is public; and an unconfigured deployment keeps working while an
unconfigured tenant reaches nothing.

The floor's "no" has two operator-configured exceptions: see
[A plugin endpoint on a private address](#a-plugin-endpoint-on-a-private-address)
and [A registered service on a private address](#a-registered-service-on-a-private-address).

### The floor

Refused for every guest- and plugin-initiated request, whatever any list says,
except the host of an endpoint the operator configured. That means a plugin
endpoint named in `--plugin-egress-allow-private` (below), or the endpoint the
worker dials for a service you registered (`--service-endpoints`, also
`--bench-svc-url`, below). The worker's own worker-to-worker address from
`--worker-service-name` is exempted the same way. Those exemptions cover only
loopback, RFC1918, CGNAT and IPv6 ULA. No operator exemption reaches
link-local, which includes `169.254.169.254`, or the unspecified, multicast and
reserved ranges. (The one client that does reach `169.254.169.254` does not go
through this policy at all. See *What this is not*.)

The ranges:

- `127.0.0.0/8`, `::1` — your worker's own API and admin surface
- `169.254.0.0/16`, `fe80::/10` — link-local, and `169.254.169.254` is cloud
  instance metadata, which on most providers hands out credentials
- `10/8`, `172.16/12`, `192.168/16` — the private network your worker sits in
- `100.64/10` (CGNAT), `fc00::/7` (IPv6 ULA), multicast, and several reserved
  ranges

IPv4-mapped IPv6 forms are covered: `::ffff:169.254.169.254` is tested as
`169.254.169.254`.

**Allowlisting a hostname does not re-admit a private address.** A host on
either list that resolves into private space is refused — that is the DNS
rebinding case, not a grant.

## `cleat_fetch` is off until you turn it on

A workflow reaches an arbitrary URL in two ways. `DurableCall("http", "fetch")`
is always available and goes through the layers above. `cleat_fetch`, the raw
host import some SDKs bind directly, is **off by default** and is enabled per
worker:

```
cleat-worker --enable-workflow-fetch
```

While it is off, every `cleat_fetch` fails and the error names this flag. The
flag grants workflows the ability to *attempt* an outbound request from this
worker. It grants no destination: the request is checked by the same floor,
operator list and tenant list as `http.fetch`, so a tenant with an empty list
still reaches nothing. Responses larger than
`--workflow-fetch-max-response-bytes` (default 1 MiB) fail the call with an
error that names the cap, rather than being cut.

It differs from `http.fetch` in two more ways. It does not send the engine's
`Idempotency-Key` header, so a destination that must deduplicate retried
requests should be reached with `DurableCall("http", "fetch")`. And it does not
resolve `${secret:name}` references: `DurableCall` substitutes them in the
request on the way out, but a `cleat_fetch` URL, header or body carrying one
is sent as the literal text. Use `DurableCall("http", "fetch")` for any request
that needs a secret.

## Operator policy

```
cleat-worker --egress-allowlist api.stripe.com,.internal-vendor.example
```

Entry forms, and only these two:

| entry | matches | does **not** match |
|---|---|---|
| `example.com` | `example.com` exactly, case-insensitively | `api.example.com` |
| `.example.com` | `api.example.com`, `a.b.example.com` | `example.com` — the apex is **excluded** |

The apex is excluded from the dotted form deliberately: an operator writing the
narrower-looking entry should not silently get the wider grant.

Empty — the default — permits every public host. It does **not** mean "deny".

### It is the only policy for requests that have no tenant

Some outbound requests are not made on any tenant's behalf:

- plugin **background loops** (`datadogexport`, `notifications`,
  `kafkaconnect`) — these are sweeps across all tenants
- requests on **auth-exempt routes**: `POST /ingest/{source_id}` and
  `GET /oauth/{provider}/callback`

There is no tenant list to consult for those, so the operator list governs them
alone. If a plugin background loop needs to reach a Kafka REST proxy or a
Datadog endpoint, that host goes in `--egress-allowlist`.

## Tenant policy

Point `cleatctl` at the database with `--db` or `CLEAT_DB_URL`, then:

```
cleatctl egress-allow list   <tenant-uuid>
cleatctl egress-allow add    <tenant-uuid> api.stripe.com .internal.example
cleatctl egress-allow remove <tenant-uuid> api.stripe.com
```

Entry forms are the operator list's. Hosts that cleat could never match are
refused at the command rather than stored — a scheme, a port, a path or a
wildcard — so a listing never shows an entry that silently does nothing.

**An empty list permits nothing.** A tenant whose list is empty cannot fetch
anything, which is the intended state for a tenant that has not asked for
egress.

Workers pick up a change within their allowlist cache TTL, 30 seconds by
default. That window is also how long a **revoked** host stays reachable.

### Verifying an on-behalf-of token

A request made with an API key that holds an `act_on_behalf` grant may carry an end user's token in
`X-Cleat-Subject-Token`. To verify it the worker fetches the issuer's discovery document and its signing keys
(JWKS). The grant's issuer is set by whoever mints the key, and the discovery document names the JWKS URL, so
neither host is chosen by the operator. **Both fetches therefore pass the operator list and the requesting
tenant's allowlist before they start**: the issuer host before the discovery request, the JWKS host before the
JWKS request.

- **"Not permitted" is 401.** It starts no request and spends no refetch budget. An IP-literal host is refused
  outright, which is stricter than the floor above (it refuses only denied ranges); an OIDC issuer is a name.
- **The one exception** is a request for an issuer whose discovery document is not cached, or was cached more
  than five minutes ago. The JWKS host is learned from that document, so that request fetches the document once
  and spends that tenant's refetch budget for that issuer (one fetch per minute, below). The document is then
  cached, and every later refusal within five minutes starts no request and spends nothing.
- **The verifier's key cache is shared across tenants** and is separate from the OAuth login cache. A tenant is
  asked on a cache hit as well, so every tenant gets the same answer whoever warmed the cache, and **only a
  successful fetch fills it**.
- **Redirects are not followed.** A redirect would reach a host no check asked about; it answers 503.
- **The budget is one fetch per minute per (tenant, issuer), per worker process.** At most 100 issuers per tenant
  can be inside their interval at once; beyond that, that tenant gets 503 with `Retry-After` and other tenants
  are unaffected.
- **An unknown `kid` inside the interval is 503 with `Retry-After`, not 401**, so a signing key the IdP has just
  rotated in is picked up within one interval. An expired token, a wrong audience or a forged signature under a
  known `kid` is answered from the cache and never causes a fetch.
- Concurrent requests from one tenant share one in-flight fetch. It is not cancelled when the client that started
  it disconnects; it is bounded by its own 10-second timeout.
- The verifier's issuer cache holds at most 4096 issuers and evicts the oldest. Several tenants together (derived:
  about nine, each at its per-tenant cap inside the five-minute TTL) can evict another tenant's entry, which costs
  that tenant one fetch and, if its budget is spent, up to one minute of 503. One tenant alone cannot.
- The pre-check has the same cache TTL lag as the rest of the tenant allowlist: a change takes effect within 30
  seconds by default.

A tenant that has not allowed its identity provider's hosts (`cleatctl egress-allow add <tenant-uuid> idp.example
keys.idp.example`) gets 401 for every subject token.

## Reading a refusal

A refusal names the layer that produced it:

```
egress to metadata.example (169.254.169.254) is refused by cleat's network
  policy: link-local, and 169.254.169.254 is cloud instance metadata -- often
  credentials
```

```
egress to api.example.com is refused by cleat's network policy: host is not on
  this deployment's egress allowlist (operator policy)
```

```
egress to api.example.com is refused by cleat's network policy: host is not on
  this tenant's egress allowlist
```

The distinction matters operationally: the second is fixed with
`--egress-allowlist`, the third with `cleatctl egress-allow`, and editing the
wrong one changes nothing.

A subject token refused by the allowlist is answered 401 by the request that
carried it, not by the dial guard: its body says the issuer or key host is not
on the tenant's egress allowlist (see "Verifying an on-behalf-of token").

### A refusal you cannot configure away says so

The three gates are checked operator → tenant → floor, and the message names
the **first** one that said no. That ordering used to mislead in one case: a
destination that is already an IP address in a denied range is refused by every
gate, so it was reported as an allowlist failure — which names a list you can
edit. `cleatctl egress-allow add 127.0.0.1` is accepted and `list` shows it
afterwards, and the next call fails anyway, now citing the floor.

A denied **address literal** is now reported by the floor directly:

```
egress to 127.0.0.1 is refused by cleat's network policy: loopback: the
  worker's own API and admin surface
```

So if a refusal names an allowlist, editing that allowlist is worth doing; if
it names a floor rule, no configuration will change it and the destination has
to move.

## A plugin endpoint on a private address

The floor refuses private address space, and for a *workflow's* fetches that is
final. A **plugin** endpoint is different: it is something you configured, on a
machine you run, and the motivating case is a self-hosted model server —
`plugins/llm`'s ollama provider defaults to `http://localhost:11434`, which the
floor refused with no way to permit it (cleat#1627).

```
cleat-worker --plugin-egress-allow-private localhost,models.internal
```

What this is and is not:

| | |
|---|---|
| scope | **plugin egress only** — a workflow's own fetches and the embedded runner are unaffected |
| granularity | one host at a time, matched exactly as the endpoint URL writes it |
| `localhost` vs `127.0.0.1` | **different entries**; the match is on the host, not the address behind it |
| wildcards | none, deliberately — a suffix form over private space is a far larger grant than this needs |
| default | empty, which permits nothing |

**It cannot reach the ranges that matter most.** Link-local (`169.254.0.0/16`,
`fe80::/10`), the unspecified addresses, multicast and the reserved ranges are
refused whatever you name, because `169.254.169.254` is cloud instance metadata
and handing that to a misconfigured endpoint is the thing this whole policy
exists to prevent. Naming such a host is accepted at startup and still refused at
call time, and the refusal says so:

```
egress to named.example (169.254.169.254) is refused by cleat's network policy:
  link-local, and 169.254.169.254 is cloud instance metadata -- often
  credentials -- and this range cannot be exempted: the metadata endpoint is the
  target the floor exists to refuse; ...
```

That wording is deliberate: you configured something and it did not apply, which
is a different situation from never having configured it, and the message has to
distinguish them or you will go looking for a flag that did not arrive.

A worker with any exemption configured logs them at startup at WARN, naming the
hosts. A worker with none logs nothing.

**One case is deliberately not covered.** A *hostname* that resolves into a
denied range — `localhost`, or a name pointing at an RFC1918 address — still
reports the allowlist first, because finding out otherwise means resolving it,
and nothing is resolved until the allowlists have permitted the host. That
ordering is what stops a workflow making the worker look up a name of its
choosing. If a name-based destination is refused by an allowlist and adding it
does not help, the address behind it is on the floor.

**A refusal is permanent, not transient.** A workflow will not retry against
it, because the answer cannot change without a configuration change.

## A registered service on a private address

A workflow's own fetches (`h.fetch`, `DurableFetch`) cannot reach private
address space. A **named service** is different: the operator registers it, and
the workflow names the service, never a host.

```
cleat-worker --service-endpoints orders=http://orders.internal:8000
```

- The guest names a service, so an unregistered name is never dialled
  (`TestAGuestCannotReachAHostTheOperatorDidNotRegister`).
- The exemption is exactly the registered endpoint's host
  (`TestAServiceEndpointIsExemptOnlyForTheHostItRegistered`), and it covers
  loopback, RFC1918, CGNAT and IPv6 ULA
  (`TestARegisteredEndpointOnLoopbackIsReachable`).
- The same exemption covers `--bench-svc-url` (a benchmarking flag that sends
  every unregistered service name to one URL), and the calls the worker makes to a
  registered service for `--ambiguity-lookup` and `--idempotency-key-ops`.
- The tenant's *egress* allowlist is not consulted, so any tenant on the worker
  may call an **open** registered service (every `--service-endpoints` entry, and
  a file entry saying `grants: open`). A **non-empty** `--egress-allowlist` still
  applies, and the host must be on it. A file entry saying `grants: required` is
  callable only by a tenant the operator has granted it — see **Per-tenant
  service grants** below.
- `--plugin-egress-allow-private` is not consulted and is not needed.
- Link-local and metadata addresses are refused, with the "cannot be exempted"
  wording (`TestARegisteredEndpointStillCannotReachInstanceMetadata`,
  `TestARegisteredEndpointIsStillSubjectToTheEgressFloor`).
- **A service can also be declared in a `--services-file`**
  ([the schema](../reference/worker-config.md#--services-file)), with a path
  template, an operations allowlist and, since cleat#4515 S2b, per-class egress
  fields. **A file entry is narrow by default: the declared host reaches loopback
  only when the entry sets `loopback: true`, and RFC1918-and-like space only when
  it sets `private: true`.** Both default `false`, and the two classes are
  separate — `private: true` does not admit `127.0.0.1`. A refused entry's message
  names the field that would admit it (`set loopback: true on the service …`),
  because an operator who sees only "refused" cannot fix it. Neither field admits
  a non-exemptible range: `169.254.169.254` is refused whatever they say, with the
  "cannot be exempted" wording. MEASURED for loopback, the class split and
  `169.254.169.254` (`TestAFileEntryOnLoopbackIsRefusedUnlessItSaysLoopback`,
  `TestAFileEntryOnAPrivateAddressIsRefusedUnlessItSaysPrivate`,
  `TestAFileEntryCannotReachMetadataWhateverItSays`,
  `TestAServicesFileEntryIsCalledThroughTheProductionGuard`); the per-class
  decision at the engine layer is MEASURED by
  `TestAClassAwareExemptionAdmitsOnlyItsOwnClass`.
- **A refusal on this path is transient, unlike a guest fetch's.** Every
  `client.Do` error for a registered service is wrapped in
  `engine.NewTransientError`, so a workflow's retry policy will retry a refused
  dial; the "permanent, not transient" sentence in the guest-fetch section above
  is about `h.fetch`, not this path. A file entry missing `loopback: true` or
  `private: true` therefore shows up as a retried failure in the log rather than
  a terminal one (pinned by
  `TestAFileEntryOnLoopbackIsRefusedUnlessItSaysLoopback`).
- **The `--service-endpoints` flag keeps the old, class-blind exemption**: a flag
  entry is exempt **by host name** for every exemptible range, with no per-class
  field. That is a documented compatibility exception (design rows 17 and 24), not
  an oversight, so a deployment migrating from the flag to the file must set
  `loopback`/`private` where it relied on the flag's blanket exemption. MEASURED
  (`TestALegacyFlagEntryIsStillExemptByName`, `TestAllThreeCallersBuildTheSameURL`).
- An operation outside an entry's `operations` is refused before any request is
  sent, in all three callers (`TestATemplateServiceCallReachesOnlyItsDeclaredOperations`,
  `TestAReplayOutsideOperationsIsRefusedBeforeDialling`,
  `TestAResolveCallOutsideOperationsIsRefusedBeforeDialling`).
- **Every declared-service request carries the operator credential and the three
  caller-identity headers** (`X-Cleat-Tenant`, `X-Cleat-Run-Id`,
  `X-Cleat-Workflow`), in all three callers — the call, the
  `--ambiguity-lookup` lookup and the `--idempotency-key-ops` replay.
  `credential_header` names the header and one of `credential_file` /
  `credential_env` supplies its value, read once at boot; the value is never
  logged, recorded, hashed (the hash carries the header name and a presence flag
  only) or put in an error. The identity headers overwrite any value the request
  already carried, and an empty identity value removes its header. READ,
  `applyServiceHeaders`; MEASURED by
  `TestADeclaredServiceSendsTheOperatorCredentialAndTheCallerIdentity`.
- **Redirects are refused**, so the credential and the identity headers never
  leave the declared host. READ, the three `CheckRedirect` sites in
  `cmd/cleat-worker/setup.go`; MEASURED by
  `TestACredentialDoesNotLeaveTheDeclaredHost`.
- **A credential over plain `http://`** to a host that is not declared private
  travels readable by anyone on the path. The design allows plain `http`
  (row 15), so this is a property of the configuration to be aware of, not a
  refusal: use `https` for a service reached across a network you do not trust.
  This is the design's allowance, not a measurement.
- **Which tenant secrets a service may receive** is bounded by its `secrets`
  allowlist if it declares one; a reference outside the list is refused
  permanently before any dial, on the call and the replay. MEASURED by
  `TestAReferenceOutsideTheServicesSecretsAllowlistIsRefusedBeforeDialling`.
- Workers that serve one tenant must carry identical declarations. The boot line
  `service declarations` carries a hash of them; compare it across workers.
- A success reply (`200`, `201`, `203` or `204`) larger than the response-body
  cap is a permanent error that names the cap, as `cleat_fetch`'s is
  (`TestARegisteredServiceCallRefusesABodyOverTheCap`). The cap is **1 MiB by
  default**; a declaration's `max_response_bytes` overrides it for that service.
  On the `--idempotency-key-ops` replay path the same reply gives "cannot say" and
  not a cut answer (`TestAReplayUnderTheOriginalKeyRefusesABodyOverTheCap`). An
  error status is still cut at the cap and classified by its status (same test),
  and a lookup under `--ambiguity-lookup` still cuts a `200` there silently, now
  at the per-service limit (READ, `ResolveCall`). A redirect is never followed
  (`TestARegisteredServiceCallDoesNotFollowARedirect`).

## Per-tenant service grants

A service declared in a `--services-file` carries a `grants` mode (cleat#4515
S4). `"grants":"required"` is **default-deny**: the tenant must have a row in
`admin.tenant_service_grants` for that service name. `"grants":"open"`, and every
`--service-endpoints` entry, is callable by any tenant on the worker. The mode is
required, there is no default, and it is part of the boot hash — two workers that
differ only in a service's `grants` report different `service declarations`
hashes.

Manage grants with `cleatctl`:

```
cleatctl service-grant list   <tenant-uuid>
cleatctl service-grant add    <tenant-uuid> <service> [service...]
cleatctl service-grant remove <tenant-uuid> <service> [service...]
```

The command cannot know which services a worker declares: it writes rows the
worker matches by name, and a name no worker declares grants nothing. It refuses
a name outside `[a-zA-Z0-9_-]` (in particular a dot, which separates a service
from its operation) rather than storing a row the worker could never match.

- **An ungranted tenant is refused permanently, before any request is sent.**
  The refusal names the service (`tenant is not granted service "billing"`) and
  is in the E005 permanent list in
  [`docs/reference/error-codes.md`](../reference/error-codes.md). MEASURED with a
  counting server that saw zero requests, plus a cross-tenant known-positive on
  the same worker and service
  (`TestAServiceFileEntryRequiresAGrantAndALegacyEntryDoesNot`).
- **A call with no tenant in context is refused permanently.** A per-tenant grant
  cannot be satisfied without a tenant, and guessing a default tenant would be
  worse than refusing. MEASURED, zero requests
  (`TestATenantlessCallToARequiredServiceIsRefused`).
- **A grant-table read failure is transient and names the read.** An outage is
  not a grant decision: the error says `reading the tenant's service grants` and
  the retry after the outage succeeds. MEASURED
  (`TestAGrantReadFailureIsTransientAndNamesTheRead`).
- **The grant is checked before any secret is resolved and before any dial.**
  MEASURED (`TestARefusedServiceCallResolvesNoSecret`).
- **A grant takes effect on the next call on every worker; a revoke reaches
  every worker within one grant-cache TTL, 30 s by default.** During that window
  a call may still succeed — **this document promises nothing stronger.** The
  asymmetry is deliberate: only an "allowed" answer is cached, a "not granted"
  answer is always re-read before the call is refused, so a refusal is never
  decided on stale data. MEASURED, both halves, with a frozen clock
  (`TestAServiceGrantRefusalIsNeverServedFromTheCache`).
- **A revoke between the first attempt and an `--idempotency-key-ops` replay
  makes the replay answer "cannot say".** The call stays `[AMBIGUOUS]` until the
  operator re-grants the service or resolves it; no request is re-sent. MEASURED,
  zero requests (`TestARevokedGrantMakesTheReplayCannotSay`).
- **The two other callers are not covered.** `--ambiguity-lookup` (`ResolveCall`)
  is a lookup about a call already sent under a grant, and `--bench-svc-url` is
  benchmark-only; neither consults the store (design rows 4 and 22). READ.
- The service name is compared **exactly** on every dialect: PostgreSQL's
  `text` equality is exact and MySQL/SQL Server carry an explicit binary column
  collation, because the worker's declaration map is an exact Go map. A grant for
  `billing` does not admit a separately declared `Billing`. MEASURED on
  PostgreSQL and pinned statically for all three
  (`TestAMiscasedServiceNameIsNotTheSameGrant`,
  `TestTheGrantColumnsAreComparedExactlyInEveryDialect`).
- `admin.tenant_service_grants` mirrors `admin.tenant_egress_allow`: a
  `(tenant_id, service)` primary key, a foreign key to `admin.tenants` with
  `ON DELETE CASCADE` (so dropping a tenant leaves no grant), and an explicit
  `tenant_id` predicate on every read rather than a row-level policy. MEASURED:
  the tenant-drop census asserts the seeded grant row is gone
  (`TestEveryTenantOwnedTableIsEmptiedByDropTenant`).

## What this is not

It is **not** a boundary against a hostile plugin. Plugins are Go compiled into
the worker; one that wanted to reach the metadata endpoint could open its own
socket. What it bounds is a plugin endpoint that is *misconfigured*, or one a
tenant supplied. The same reasoning is recorded in `migrations/postgres/063`
for why plugin row-level security is not a boundary against a hostile plugin
either.

One client is deliberately exempt and it is worth knowing why: the AWS IAM
credential chain in the `blobstore` plugin reaches `169.254.169.254` *by
design*, because that is how EC2 instance-profile and ECS task-role credentials
are obtained. Its destination comes from the AWS SDK rather than from a tenant,
a config or a workflow, so nothing a guest supplies reaches it.

## Related

- `docs/operations/deploying-to-production.md` — where `--egress-allowlist`
  belongs in a deployment
- cleat#1565 — the issue this implements, including the measurements behind the
  floor's contents
