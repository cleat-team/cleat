# Workflow Versioning

Every compiled workflow is a versioned WASM artifact stored in the database.
Workflows run for days to months, and during that time code changes. A workflow
**must** continue executing against the exact code version it was started with,
and child workflows **must** get the correct version.

## How versions work

Workflow versions are monotonic integers (1, 2, 3, ...). Each `(name, version)`
pair identifies a specific WASM binary in the `workflow_defs` table. Workflow
instances are pinned to their `def_version` at creation time and never change.

Deploying a new version writes a row, not a service deployment: a deploy is an
upsert on `(tenant, name, version)`, so a new version adds a row and a redeploy
of an existing version updates it. Workers are a stable runtime that loads the
right WASM blob for each instance.

A redeploy of identical bytes is harmless and still updates the version's deploy
options. A redeploy of different bytes onto a version that still has open runs
is refused, because those runs replay their recorded history under whatever
bytes the version holds, and replacing the bytes under a live run can make it
diverge (cleat#3497). One case is let through: when the old and the new build
carry the same non-empty `source_digest` (a Python rebuild of unchanged source,
which is not byte-reproducible), the redeploy succeeds and keeps the bytes
already deployed (cleat#4545). To change the code that open runs will see, build
a higher version and let them keep their original code. A direct database
deploy can override the refusal with `--force`; the worker's upload API answers
`409` instead. See
[Choose a direct database or worker target](../how-to/deploy-workflows.md#choose-a-direct-database-or-worker-target).

## Deployment tags (channels)

Tags let you label versions for different purposes:

| Tag | Convention | Example |
|-----|------------|---------|
| `stable` | Production default | The version serving live traffic |
| `canary` | Pre-release testing | New version getting a small % of traffic |
| `latest` | Always MAX(version) | Resolved automatically, not stored |
| Custom | A/B experiments | `experiment-b`, `redesign-v2` |

Tags are stored in `workflow_tags`, keyed by `(tenant_id, workflow_name, tag)`.
Within a tenant, each tag points to one version of a workflow. The historical
SQL below predates the tenant-qualified key.

```sql
-- DIRECT DATABASE CHANGE: manual tag writes bypass the tags API's tenant and version checks.
-- Use PUT /api/workflows/{name}/tags to set or move a tag, or DELETE /api/workflows/{name}/tags/{tag} to remove it.
-- Assign a tag
INSERT INTO workflow_tags (workflow_name, version, tag)
VALUES ('Payment', 3, 'stable')
ON CONFLICT (workflow_name, tag) DO UPDATE SET version = 3;

-- Move the stable tag to a new version
UPDATE workflow_tags SET version = 5
WHERE workflow_name = 'Payment' AND tag = 'stable';
```

Set or move a tag with `PUT /api/workflows/{name}/tags` and a JSON body such
as `{"tag":"stable","version":5}`. Remove it with
`DELETE /api/workflows/{name}/tags/{tag}`.

## Child workflow binding policies

When a parent workflow spawns a child, the engine resolves which version of the
child to use. The policy is embedded in the parent's WASM metadata at build
time (in the `cleat.metadata` custom section).

**The default.** A build with no `--channel` and no target (`--db`, `--worker-url`
and the other ways of naming one) embeds the `latest` policy, whatever the
`cleat.lock` holds. A parent built that way takes the newest non-deprecated
child version each time it creates a child, including a parent that is already
running, unless the code names a version or a runtime override applies (see the
resolution priority below). With a target set, the default is `--channel stable`.
For production, choose one deliberately: `--channel stable` to follow a tag you
move, or `--channel frozen` to pin the versions known at build time.

### Available policies

| Policy | Behavior | Use case |
|--------|----------|----------|
| `frozen` | Use the exact versions pinned at build time. Never resolve at runtime. | **Production stability**: old parent always uses old children, even when newer child versions exist |
| `stable` | Resolve to whichever version currently has the `stable` tag at child creation time. | **Managed rollouts**: move the `stable` tag to upgrade all parents at once |
| `latest` | Always use the highest non-deprecated version at runtime. | **Development**: always pick up latest changes |
| `tag:X` | Always resolve to the version with tag `X`. | **A/B testing**: `tag:experiment-b` or `tag:canary` |
| (empty) | Backwards-compatible default. If `ChildVersions` is populated → `frozen`. Otherwise → `latest`. | Existing workflows without a policy |

### Resolution priority

When creating a child workflow:

1. **Explicit version** — `ChildWorkflowOptions{Version: N}` in workflow code (overrides everything)
2. **Runtime override** — `CLEAT_CHILD_BINDING_OVERRIDE=latest` env var or `--child-binding-override` flag
3. **Binding policy** — from WASM metadata (`frozen`, `stable`, `latest`, `tag:X`)
4. **Fallback** — database resolves to `MAX(version)` where `NOT deprecated`

### Setting the policy at build time

```
# Production: pin to whatever is tagged "stable" right now
cleat --tenant <tenant-uuid> build --channel stable

# Development: always use latest at runtime
cleat build --channel latest

# Canary: follow the "canary" tag
cleat --tenant <tenant-uuid> build --channel canary

# Custom tag
cleat --tenant <tenant-uuid> build --channel experiment-b
```

The `--channel` flag determines both:
- Which versions are resolved into `ChildVersions` in the WASM metadata
- What `ChildBindingPolicy` is embedded (controls runtime behavior)

**Default**: `--channel stable` when a target, such as `--db` or `--worker-url`, is set, `--channel latest` otherwise.

The `--tenant` flag (or `CLEAT_TENANT_ID` env var) scopes all build-time database queries
to a specific tenant. This is required in multi-tenant installations so that tag resolution
(e.g., "what version has the `stable` tag?") returns the correct answer for the target tenant.
When omitted, the zero UUID is used (suitable for single-tenant setups).

### How the lock file works

`cleat build --channel stable` writes a `cleat.lock` file:
```json
{
  "version": 2,
  "policy": "stable",
  "entries": {
    "Payment": 3,
    "Inventory": 2,
    "Notification": 7
  }
}
```

The lock file is a snapshot of what was resolved at build time. It gives you
reproducible builds without a database connection. Commit it to version control.

With policy `"frozen"`, the lock file entries are authoritative — the child
version is exactly what was pinned. With policy `"stable"`, the entries record
what was stable at build time (for auditing), but runtime resolution re-queries
the `stable` tag so you can move the tag without rebuilding.

### Which child names the build can pin

The build reads child names from the source. A name that is a compile-time
constant is pinned: a string literal, a named `const`, or a constant expression
such as `prefix + "-child"`. A name computed at run time (a variable, a
parameter, the result of a call) cannot be known at build time, so it gets no
entry in `ChildVersions` and no line in `cleat.lock`.

Under `cleat build --channel frozen` that is an error, because a frozen build
promises exactly-this-version children: the build stops and prints each such
call as `file:line: ChildWorkflow(expr)`. Name those children with a `const`.
Under any other channel the child resolves at the point of use, as that channel
says, and the build is unchanged. `cleat lock` warns about each such call and
leaves it out of the lock (cleat#3500).

The build reads only the workflow's own package. A child started from an
**imported** package (a helper module, `dagrun`) is not visible to it, so its
name is neither refused nor discovered. A frozen build carries every entry in
`cleat.lock` into the metadata, so list such a child in the lock by hand and it
is pinned. That holds with `--db` too: the build re-resolves the children it can
see against the database and keeps every other entry in the lock as it was, both
in the file and in the pins (cleat#3508). The cost of keeping them is that an
entry for a child that is no longer called also stays, so remove a stale entry
from `cleat.lock` by hand. `cleat lock` does not prune either. `cleat lock
<package>` re-resolves the children the scan finds and keeps every other entry
as it was, and `cleat lock --update` with no package re-resolves every name in the
lock, replacing a version you chose, and prints each version it moved
(cleat#3521). With no lock, nothing can pin it: the build says so and the child
resolves to the highest deployed version at runtime.

## Use cases

### 1. Development: always pick up latest child changes

```
cleat build --channel latest
```

The parent's WASM metadata gets `child_binding_policy: "latest"`. At runtime,
every `ChildWorkflow("Payment", ...)` call resolves to the highest-numbered
non-deprecated version. No lock file needed.

To temporarily force latest without rebuilding:
```
cleat-worker --child-binding-override=latest
# or
export CLEAT_CHILD_BINDING_OVERRIDE=latest
```

This is scoped to the worker process — useful for debugging a single developer's
environment without affecting other workers.

### 2. Production: old parent uses old children (frozen)

```
cleat build --channel frozen
```

`--channel frozen` embeds the `frozen` policy and pins the child versions known at
build time, read from `cleat.lock` or resolved through the target.

With `"frozen"`, the parent workflow compiled as version 1 will always spawn
child `Payment` version 3 (what was pinned at build time), even after
`Payment` v5 is deployed. This guarantees that an old parent runs all the way
through using the child versions it was tested with.

### 3. Managed rollout: move the stable tag

1. Deploy the new child version with `cleat deploy --name Payment payment-v5.wasm`.
2. Call `PUT /api/workflows/Payment/tags` with `{"tag":"canary","version":5}`.
3. Build a canary parent with `cleat build --channel canary` and validate it.
4. Promote the child with `PUT /api/workflows/Payment/tags` and
   `{"tag":"stable","version":5}`.

Parents built with `--channel stable` and `"stable"` policy automatically pick
up the new version next time they spawn a child — no rebuild needed.

### 4. A/B testing

Deploy both versions, then call `PUT /api/workflows/Payment/tags` once with
`{"tag":"experiment-a","version":4}` and once with `{"tag":"experiment-b","version":5}`.

Build two parent variants:
```
cleat build --channel experiment-a -o parent-a.wasm
cleat build --channel experiment-b -o parent-b.wasm
```

At the top level, use routing rules for traffic splitting:
```
cleatctl routing set Payment 4 --weight 0.9   # 90% to v4
cleatctl routing set Payment 5 --weight 0.1   # 10% to v5
```

When starting workflows via the API, the system evaluates routing rules and
picks a version by weighted random selection.

### 5. Debugging a stuck workflow

If a production workflow is using an old child version and you suspect a bug
is fixed in the latest:

```
# Restart the worker with the override
cleat-worker --child-binding-override=latest
```

Or for a specific workflow start:
```
curl -X POST /api/workflows/OrderProcessor/start \
  -H "X-Cleat-Child-Binding: latest" \
  -d '{"input": {...}}'
```

This forces all child workflows to use the latest version, overriding whatever
policy is in the WASM metadata. Remove the override when done debugging.

## Tenant isolation

All versioning data is tenant-scoped:
- `workflow_defs` is isolated by tenant (via RLS in Postgres, tenant column in MySQL)
- `workflow_tags` follows the same tenant isolation
- `workflow_routing` is tenant-scoped
- `workflow_instances.def_version` is immutable per-instance

A tag set in one tenant does not affect another tenant. This means `stable` in
tenant-A's Payment workflow can point to v3 while tenant-B's points to v5.

## Plugin versions are separate

Workflow versions and plugin versions are different concepts. Plugins use
semver (e.g., `>=1.2.0`) because they're consumed as libraries with
compatibility ranges. Workflow versions use monotonic integers because
they're discrete versions of a business process. See
[plugin-system.md](plugin-system.md) for plugin versioning.

## Version lifecycle

```
Deploy v1  →  Deploy v2  →  Deploy v3  →  Deprecate v1  →  Purge v1
                                                              (zero active instances)
```

- `cleatctl deploy workflow Payment --wasm payment.wasm` — deploys a new version
- `cleatctl versions deprecate Payment 1` — prevents new instances from using v1
- `cleatctl versions purge Payment 1` — permanently deletes the WASM binary
- `cleatctl versions gc` — garbage-collects versions with zero active instances

Deprecated versions are excluded from `latest` resolution but can still be
referenced explicitly or by tag.

## Continue-As-New

Long-running workflows can upgrade to a new version mid-flight:
```go
// In workflow code:
h.ContinueAsNewWithVersion(newInput, 3) // restart with version 3
```

This creates a new instance with `def_version=3`, carrying forward state.
The new instance runs the new code from that point. See the SDK docs for
details on state migration between versions.
