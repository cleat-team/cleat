# Security Policy

## Supported Versions

cleat is pre-1.0: every release is a `0.x` release. The cleat project provides
security updates for the following versions:

| Version                        | Supported          |
|--------------------------------|--------------------|
| The latest `0.x` minor release | :white_check_mark: |
| Any earlier minor release      | :x:                |

Only the latest minor release receives security patches. Before 1.0 a minor release can
change behaviour, so read the upgrade notes at the top of `CHANGELOG.md` and
`docs/operations/upgrading.md` before you upgrade. Users are strongly encouraged to
upgrade to the latest version to ensure they receive security fixes. This table will be
restated when cleat reaches 1.0.

## Scope Boundaries

### In Scope

The following areas are considered in scope for security reports:

- **WASM sandbox escapes** -- vulnerabilities that allow a compiled WASM module to
  escape the wasmtime sandbox and execute arbitrary code on the host, access
  the host filesystem, or make unintended network calls. Reports against the
  wazero runtime that CLI and test tooling still uses (`cleatctl replay|debug`,
  `cleat-bench`, `cleat/wasmtest`) are also in scope; see the threat model below
  for which one runs what.
- **PostgreSQL injection via event history** -- SQL injection vectors where crafted
  workflow inputs, signal payloads, or event history data could manipulate database
  queries executed by the worker daemon.
- **Worker compromise** -- vulnerabilities that allow an attacker to take control of
  a `cleat-worker` process, including RCE, privilege escalation, or unauthorized
  access to the PostgreSQL database via worker credentials.
- **Denial of service against the worker** -- vectors that cause worker crashes,
  infinite loops, or resource exhaustion from crafted workflow inputs or WASM modules.
- **Secrets in workflow state** -- vulnerabilities that leak sensitive data (e.g.,
  database credentials, API keys, PII) through workflow event history, logs, metrics,
  or error messages.
- **Authentication and authorization bypass** -- flaws in the worker REST API or web
  UI that allow unauthorized access to workflow data, schedule management, or
  administrative operations.
- **Supply chain** -- compromises of the build pipeline, Go module dependencies,
  or the published CLI binaries.

### Out of Scope

The following areas are considered out of scope for security reports:

- **Application-level bugs in user workflows** -- logic errors, business rule
  violations, or data integrity issues in workflow code compiled to WASM.
  These are the responsibility of the workflow author.
- **Vulnerabilities in user-compiled WASM modules** -- security issues within the
  WASM binaries that users compile and deploy. Cleat provides the runtime boundary;
  the content of user modules is their own responsibility.
- **Vulnerabilities in user application code** -- security issues in services called
  via `DurableCall`. The cleat runtime passes requests and responses but does not
  validate service implementation security.
- **Dependency vulnerabilities in user projects** -- insecure dependencies in
  projects that use the cleat SDK, unless the cleat SDK itself introduces them.
- **Social engineering, phishing, or physical attacks** -- attacks against
  individual developers or infrastructure operators.

## AI/LLM Disclosure Requirement

If you used AI/LLM tools (including but not limited to ChatGPT, Claude, Copilot,
Gemini, or code generation assistants) to discover or analyze a vulnerability,
you must:

1. **State this explicitly** in the initial report. Include the tool name and
   version where applicable.
2. **Share the full conversation or prompt history** that led to the discovery,
   if possible and permissible.
3. **Indicate whether the AI tool identified a novel vulnerability** or merely
   helped analyze a finding you made through manual testing.

This information helps our security team assess the root cause, determine
remediation priority, and improve the project's security posture against
AI-assisted exploitation vectors. We will not penalize reporters for using
AI tools -- we simply require transparency.

## Exact Reproduction Requirements

All security reports must include:

- **Minimal Go workflow reproduction** -- a self-contained workflow file (or
  set of files) that triggers the issue. Include the workflow source, any
  required input data, and the expected vs. actual behavior.
- **Cleat version** -- the exact version or commit SHA where the vulnerability
  was observed. Include the output of `cleat version` or the Git commit hash.
- **PostgreSQL version** -- output of `SELECT version();` or the PostgreSQL
  version string (e.g., "PostgreSQL 16.2 on x86_64-pc-linux-gnu").
- **Operating system** -- OS name, version, and architecture (e.g.,
  "Linux Ubuntu 24.04 x86_64" or "macOS 15.0 arm64").
- **Go version** -- output of `go version`.
- **Worker invocation** -- the exact command line or configuration used to start
  `cleat-worker`, including all flags and environment variables.
- **Deployment topology** -- whether single worker or multi-worker, database
  connection details (host/port only, no credentials), and any proxy/load
  balancer configuration.
- **Logs and stack traces** -- relevant worker logs, PostgreSQL logs, or panic
  output. Remove any sensitive or personally identifiable information.

Reports lacking reproduction steps will be returned with a request for
additional detail.

## Disclosure Timeline

Cleat follows a **90-day disclosure policy**:

| Day | Event |
|-----|-------|
| **Day 0** | Report received. Security team acknowledges within 72 hours. |
| **Day 1-30** | Investigation, triage, and development of a fix. |
| **Day 31-60** | Internal testing and release preparation. |
| **Day 61-90** | Coordinated disclosure window. |

- We will work with the reporter to agree on a disclosure date. If the reporter
  wishes to disclose earlier (e.g., for academic publication), we ask for
  reasonable advance notice.
- If a fix requires more than 90 days, we will communicate the timeline and
  rationale to the reporter and negotiate an extension.
- If the vulnerability is being actively exploited in the wild, we may accelerate
  the timeline and issue an emergency release.
- We expect coordinated disclosure: please do not publish vulnerability details
  before the agreed-upon date without consulting us first.

## Contact

- **Email**: security@cleat.dev (placeholder -- not yet monitored)
- **GitHub Security Advisories**: https://github.com/cleat-team/cleat/security/advisories/new
  (preferred reporting method)

We encrypt sensitive communications using PGP. Our security team's PGP key
fingerprint is available on the GitHub security advisories page.

## Threat Model

### WASM Sandbox Boundary

> Corrected 2026-09-06. This section said cleat "uses wazero ... to execute
> compiled WASM modules", named the wazero runtime as the trust boundary and as
> the enforcer of memory bounds, and gave the host-function count as 15. A
> worker has not executed a workflow on wazero since #459 (2026-08-10) deleted
> the wazero backend. Getting this wrong in *this* file is the costliest place
> to get it wrong: it tells a security researcher which runtime to look at, and
> it named one that a production worker does not run.
>
> The count was corrected to 52 in that pass and was 54 by 2026-09-13, so
> 2026-09-13 removed it rather than correcting it again (cleat#1414). `ABI.md`
> §2 is the enumeration, and it is the one place a guard checks.

Cleat uses [wasmtime](https://wasmtime.dev/) to execute compiled WASM modules on
a worker. It is the only WASM backend cleat has; a build without CGO constructs
no backend and the worker exits 1 at startup rather than running unfenced. The
threat model assumes:

- **Trust boundary**: The wasmtime backend and the host worker process are
  trusted. The WASM module is untrusted.
- **Capabilities**: WASM modules have access only to the cleat host function
  imports (`cleat_call`, `cleat_sleep`, etc. -- `ABI.md` §2 lists them, and
  `scripts/check-doc-consistency.sh` fails CI if that list and
  `engine/imports.go` disagree). They cannot access the filesystem, network, environment
  variables, or system clock except through these host functions.
- **Memory isolation**: Each WASM module has its own linear memory. The wasmtime
  store enforces memory bounds (256 MiB per module by default,
  `--wasm-memory-max-mb`); modules cannot read or write outside their
  allocated memory region.
- **A second runtime, outside the worker**: [wazero](https://github.com/tetratelabs/wazero)
  is still in the tree as `engine.Runtime` and still executes guest code under
  CLI and test tooling -- `cleat run_embedded`, `cleatctl replay|debug`,
  `cleat-bench`, `cleat/wasmtest`. **It cannot be fenced for a compute-bound
  guest** (measured three ways, all failing -- see
  `docs/explanation/security-model.md`), so a runaway guest under those tools is
  not stopped. No worker is exposed to this; a developer running an unfamiliar
  module locally is.
- **Denial of service**: A malicious or buggy WASM module could enter an infinite
  loop or allocate excessive memory. The worker enforces execution timeouts and
  resource limits at the instance level.
- **Data flow**: Workflow inputs and outputs cross the WASM boundary via a
  pointer+length protocol through a scratch memory region. Host functions validate
  pointer bounds and length before reading or writing.

**Attack vector**: A compromised WASM module attempting to escape the sandbox,
read host memory, or execute unauthorized host system calls.

### PostgreSQL as Trust Boundary

The PostgreSQL database is a critical trust component:

- **Trust boundary**: The database is trusted. All workers and CLI tools that
  connect to it must authenticate with valid credentials.
- **Data integrity**: Event history, workflow definitions, and workflow state are
  stored in PostgreSQL. Corruption or unauthorized modification of this data
  could lead to incorrect workflow execution, replay divergence, or data leakage.
- **Event history checksum verification** (enabled by default): Each event in the
  history carries a SHA-256 checksum that chains to the previous event, forming a
  tamper-evident hash chain. On every workflow replay, the worker verifies the
  entire chain from the first event to the latest. If any checksum does not match
  (indicating tampering, corruption, or a partial write), the replay is aborted
  with an error. This protects against database-level tampering, storage corruption,
  and WAL replay corruption. Verification can be disabled with
  `--disable-checksum-verification` for bulk replay or performance-sensitive
  environments, but this removes the ability to detect tampered event history
  and could lead to silent replay divergence.
- **Injection vectors**: Workflow inputs and signal payloads pass through
  PostgreSQL as JSONB. While JSONB is typed and parameterized queries are used,
  any SQL injection in event history processing would compromise the entire
  system.
- **Multi-worker isolation**: Workers claim instances via `SELECT ... FOR UPDATE
  SKIP LOCKED`. A malicious worker could claim instances and fail to process them,
  blocking progress. Heartbeat monitoring and reaper goroutines mitigate this.
- **Credential management**: Database credentials should be provisioned with the
  minimum necessary privileges (INSERT/UPDATE/SELECT on workflow tables, CREATE
  for schema migrations). Never use a superuser account for worker connections.

**Attack vector**: An attacker gaining database access could read, modify, or
delete workflow data, or inject malicious event history that alters workflow
replay behavior.

- **Tenant isolation is enforced in the SQL, not by the database.** On every
  dialect the load-bearing layer is statement-level tenant predicates in cleat's
  own queries, gated at authoring time per dialect. Row-level security is a
  backstop underneath it. READ (`migrations/`): its coverage differs sharply:
  PostgreSQL forces RLS on 24 of 32 tenant-bearing tables, SQL Server binds read-only FILTER predicates
  to 19 and, since cleat#2205, write-blocking BLOCK predicates to the same 19,
  and MySQL has none and is single-tenant only by decision (`tiers.yaml` D1).
  Both SQL Server predicates are additionally inert for a `cleat_admin`
  connection. So a write from that connection, or from MySQL's own application
  code, that escaped the statement-level gate would not be caught by the
  database.
  `docs/reference/multi-tenancy.md` carries the measured table, checked on every
  run by `engine/the_documented_tenant_coverage_is_measured_test.go`.

### Worker Compromise Impact

If a `cleat-worker` process is compromised:

- **Database access**: The worker has credentials to read and write workflow data.
  A compromised worker could exfiltrate or corrupt the entire workflow database.
- **WASM module cache**: Workers cache WASM modules in memory. An attacker with
  worker access could read or replace cached modules.
- **REST API**: If the worker exposes an API (`--api-addr`), a network-level
  attacker could submit signals, manage schedules, or trigger workflow executions.
  The REST API should be bound to a trusted network or protected by a reverse
  proxy with authentication.
- **Horizontal spread**: Workers are designed to be stateless and interchangeable.
  Compromise of one worker does not directly compromise others, but shared
  database credentials could enable lateral movement.

**Mitigations**:
- Run workers with the minimum necessary OS privileges (not root).
- Bind the REST API to localhost or an internal network, not a public interface.
- Use connection pooling with encrypted connections (TLS) to PostgreSQL.
- Monitor worker heartbeats and set up alerts for anomalous behavior.
- Regularly rotate database credentials and use short-lived tokens where possible.
- Enable PostgreSQL audit logging for workflow tables.

### Dependencies and Supply Chain

- **Go modules**: All dependencies are fetched via the Go module proxy and
  verified using `go.sum` checksums. Dependabot is configured for automated
  update notifications.
- **wasmtime**: As the only WASM backend, wasmtime (via
  `bytecodealliance/wasmtime-go`) is a critical dependency. We track its
  security advisories and update promptly.
- **wazero**: still a dependency, and still executes guest code under CLI and
  test tooling. Tracked on the same terms.
- **WASM toolchains**: The standard Go toolchain (targeting wasip1) is the
  compilation tool for Go workflows, not a runtime dependency. WASM binaries
  are compiled by the workflow author, not by the cleat project
  infrastructure.
- **Node.js dependencies**: The web UI build dependencies are development-only
  and not present in the worker runtime binary.

## Reporting Process

1. **Do not file a public GitHub issue** for security vulnerabilities.
2. Submit a report via [GitHub Security Advisories](https://github.com/cleat-team/cleat/security/advisories/new)
   or email **security@cleat.dev**.
3. You will receive an acknowledgement within 72 hours.
4. We will maintain confidentiality throughout the investigation and fix process.
5. We will add you to the advisory and credit you (unless you prefer to remain
   anonymous) when the fix is published.

We appreciate your help in keeping cleat and its users safe.
